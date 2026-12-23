package main

import (
	"encoding/json"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/llm"
)

// TestDemoGIF records docs/media/review-app-demo.gif: a sales project run from the local review
// app alone, from the Operate page through a confirmed paid job, review, a dataset, a dry-run
// fine-tune and its evaluation to the registry's lineage. It drives the app over HTTP as
// TestWebOperations does and screenshots each step with headless Chrome. It runs only when
// DEMO_GIF names the file to write:
//
//	DEMO_GIF=$PWD/docs/media/review-app-demo.gif go test ./cmd/ft -run TestDemoGIF -count=1
//
// DEMO_FRAMES=<folder> also keeps each frame as a PNG there.
func TestDemoGIF(t *testing.T) {
	out := os.Getenv("DEMO_GIF")
	if out == "" {
		t.Skip("DEMO_GIF not set")
	}
	if !filepath.IsAbs(out) {
		t.Fatal("DEMO_GIF must be an absolute path")
	}
	chrome := os.Getenv("CHROME")
	if chrome == "" {
		chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}

	// A stand-in for a paid model: the dry-run replies, slowed down so progress shows, behind
	// an OpenAI-compatible endpoint, so generation asks for confirmation like a real model does.
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		time.Sleep(400 * time.Millisecond)
		text, _ := llm.DryRunResponder(llm.Request{Messages: req.Messages})
		in := 0
		for _, m := range req.Messages {
			in += llm.EstimateTokens(m.Content)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": text}}},
			"usage":   map[string]int{"prompt_tokens": in, "completion_tokens": llm.EstimateTokens(text)},
		})
	}))
	defer model.Close()

	_, dir := salesProject(t)
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(dir, "fake-provider"))
	t.Setenv("FT_LLM_BASE_URL", model.URL)
	t.Setenv("FT_LLM_API_KEY", "demo-key-not-real")
	path := filepath.Join(dir, "ft.yaml")
	b, _ := os.ReadFile(path)
	y := strings.Replace(string(b), "operators: []", "operators: [felix]", 1)
	y = strings.Replace(y, "llm:\n  model: \"\"\n  pricing:\n    input_per_m: 0\n    output_per_m: 0",
		"llm:\n  model: \"teacher-model\"\n  pricing:\n    input_per_m: 3\n    output_per_m: 15", 1)
	if y == string(b) || !strings.Contains(y, "teacher-model") {
		t.Fatal("couldn't set the model in ft.yaml")
	}
	os.WriteFile(path, []byte(y), 0o644)

	shots := t.TempDir()
	profile := t.TempDir()
	var frames []frame
	snap := func(name, url string, w, h int) image.Image {
		file := filepath.Join(shots, name+".png")
		cmd := exec.Command(chrome, "--headless=new", "--disable-gpu", "--hide-scrollbars", "--user-data-dir="+profile,
			fmt.Sprintf("--window-size=%d,%d", w, h), "--force-device-scale-factor=0.75", "--virtual-time-budget=1500",
			"--screenshot="+file, url)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("chrome %s: %v\n%s", name, err, out)
		}
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		img, err := png.Decode(f)
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	page := func(name, body string, w, h int) image.Image {
		file := filepath.Join(shots, name+".html")
		os.WriteFile(file, []byte(body), 0o644)
		return snap(name, "file://"+file, w, h)
	}
	const steps = 10
	add := func(w *web, path, caption string, delay int) {
		if w.err != nil {
			return
		}
		n := len(frames)
		bar := page(fmt.Sprintf("cap%02d", n), captionHTML(n, steps, caption), 1280, 72)
		shot := snap(fmt.Sprintf("page%02d", n), w.host+w.base+path, 1280, 760)
		frames = append(frames, frame{stack(bar, shot), delay})
	}

	old := serveReview
	serveReview = func(ln net.Listener, h http.Handler) error {
		hs := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		go hs.Serve(ln)
		defer hs.Close()
		w := &web{host: "http://" + ln.Addr().String(), base: "/p/sales",
			c: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}

		frames = append(frames, frame{page("title", titleHTML, 1280, 832), 300})

		w.get("/ops")
		add(w, "/ops", "Operators run the project from the Operate page: builds, exports, backups, worlds and uploads", 350)
		w.done("/ops/world", url.Values{"pack": {"c74111"}, "seed": {"1"}, "split": {"train"}})
		w.done("/ops/world", url.Values{"pack": {"c74111"}, "seed": {"2"}, "split": {"eval"}})
		w.done("/ops/world", url.Values{"pack": {"meddicc-demo"}, "seed": {"2"}, "split": {"eval"}})
		add(w, "/sales/worlds/train-c74111-1", "Generate a synthetic sales world: accounts, deals and who plays which role", 300)

		// Every job has a form; generation from a world runs free here.
		w.get("/start/source.generate.extraction")
		add(w, "/start/source.generate.extraction", "Every CLI job has a form, and starts the same operation the CLI runs", 300)
		w.job("source.generate.extraction", url.Values{"world": {"train-c74111-1"}, "n": {"30"}, "fake": {"true"}})
		w.job("source.generate.extraction", url.Values{"world": {"eval-c74111-2"}, "n": {"8"}, "fake": {"true"}})
		w.job("source.generate.extraction", url.Values{"world": {"eval-meddicc-demo-2"}, "n": {"6"}, "fake": {"true"}})

		// A paid job, the quality run with its judge model: the estimate, then the confirmed run.
		w.get("/start/quality.run")
		_, loc := w.post("/start/quality.run", url.Values{})
		id := ""
		if m := jobID.FindStringSubmatch(loc); m != nil {
			id = m[1]
		} else {
			w.fail("start quality run: redirected to %q", loc)
		}
		token := regexp.MustCompile(`name="token" value="([^"]+)"`)
		var tok []string
		for end := time.Now().Add(30 * time.Second); w.err == nil && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if tok = token.FindStringSubmatch(w.get("/jobs/" + id)); tok != nil {
				break
			}
		}
		if w.err == nil && tok == nil {
			w.fail("job %s never asked for confirmation", id)
		}
		add(w, "/jobs/"+id, "A paid job stops at its estimate: nothing is spent until an operator confirms", 400)
		if tok != nil {
			if _, loc := w.post("/jobs/"+id+"/confirm", url.Values{"token": {tok[1]}}); w.err == nil && strings.Contains(loc, "changed=") {
				w.fail("confirmation refused: %s", loc)
			}
		}
		// Wait until the confirmed pass has judged a few records, so the frame shows progress.
		judged := regexp.MustCompile(`Progress: ([1-9][0-9]*)/[0-9]+`)
		for end := time.Now().Add(30 * time.Second); w.err == nil && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if m := judged.FindStringSubmatch(w.get("/jobs/" + id)); m != nil && atoi(m[1]) >= 3 {
				break
			}
		}
		add(w, "/jobs/"+id, "The job runs with live progress, its cost so far and its log, and can be cancelled", 300)
		for end := time.Now().Add(120 * time.Second); w.err == nil; time.Sleep(100 * time.Millisecond) {
			body := w.get("/jobs/" + id)
			if strings.Contains(body, `tag good">succeeded`) {
				break
			}
			if strings.Contains(body, `tag bad">`) || time.Now().After(end) {
				w.fail("quality run didn't succeed:\n%s", body)
			}
		}
		add(w, "/queue?all=1", "Checks done, reviewers approve, edit or reject each record", 300)
		if n := w.approveQueue(); w.err == nil && n < 20 {
			w.fail("approved only %d records", n)
		}
		w.done("/ops/gold-export", nil)
		w.job("quality.run", url.Values{"fake": {"true"}})
		built := w.done("/ops/build", url.Values{"seed": {"0"}, "train": {"0.8"}, "val": {"0.1"}, "test": {"0.1"}})
		version := regexp.MustCompile(`/p/sales/datasets/([0-9a-f]+)"`).FindStringSubmatch(built)
		if w.err == nil && version == nil {
			w.fail("no dataset version in\n%s", built)
		}
		if w.err == nil {
			add(w, "/datasets/"+version[1], "Approved records freeze into a content-hashed dataset version with train, validation and test splits", 300)
		}

		sub := w.job("run.submit", url.Values{"config": {"configs/extractor-fake.yaml"}, "fake": {"true"}})
		runID := ""
		if m := regexp.MustCompile(`/p/sales/runs/([A-Za-z0-9_.-]+)"`).FindStringSubmatch(sub); m != nil {
			runID = m[1]
		} else if w.err == nil {
			w.fail("the submit job links no run:\n%s", sub)
		}
		for i := 0; w.err == nil && i < 20; i++ {
			if strings.Contains(w.get("/runs/"+runID), `State: <span class="tag good">succeeded`) {
				break
			}
			w.job("run.refresh", url.Values{"run_id": {runID}})
		}
		w.job("evaluation.run", url.Values{"run_id": {runID}, "fake": {"true"}})
		add(w, "/runs/"+runID, "Fine-tune and evaluate: F1 per pack against held-out gold, and the gate's verdict", 400)
		w.done("/ops/register", url.Values{"run_id": {runID}})
		add(w, "/registry/"+runID, "The registry keeps the lineage: which records, approved by whom, went into the model", 350)
		add(w, "/jobs", "Every job, started from the app or the CLI, in one list", 400)
		return w.err
	}
	defer func() { serveReview = old }()
	ft(t, "review", "serve", "--addr", "127.0.0.1:0", "--no-agent")

	if len(frames) != steps+1 {
		t.Fatalf("%d frames, want %d", len(frames), steps+1)
	}
	// DEMO_FRAMES, if set, also keeps each frame as a PNG there, to look at one by one.
	if keep := os.Getenv("DEMO_FRAMES"); keep != "" {
		for i, f := range frames {
			fh, err := os.Create(filepath.Join(keep, fmt.Sprintf("frame%02d.png", i)))
			if err != nil {
				t.Fatal(err)
			}
			png.Encode(fh, f.img)
			fh.Close()
		}
	}
	if err := writeGIF(out, frames); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(out)
	t.Logf("wrote %s: %d frames, %d KB", out, len(frames), st.Size()/1024)
}

const titleHTML = `<!doctype html><html><body style="margin:0;height:100vh;display:flex;align-items:center;justify-content:center;
background:#0f172a;color:#f8fafc;font:16px -apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif">
<div style="text-align:center;max-width:900px">
<div style="font-size:52px;font-weight:700;letter-spacing:-1px">ft review serve</div>
<div style="font-size:26px;margin-top:18px;color:#cbd5e1">Run a whole fine-tuning project from the browser</div>
<div style="font-size:19px;margin-top:40px;color:#94a3b8;line-height:1.6">worlds → generation → paid checks with a confirmed estimate → review<br>
→ dataset version → fine-tune → evaluation → registry</div>
<div style="font-size:15px;margin-top:48px;color:#64748b">A dry run on this machine: the models are offline stand-ins, so the scores are made up.</div>
</div></body></html>`

func captionHTML(n, total int, text string) string {
	return fmt.Sprintf(`<!doctype html><html><body style="margin:0;height:100vh;display:flex;align-items:center;gap:18px;padding:0 28px;
background:#0f172a;color:#f8fafc;font:22px -apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif">
<span style="flex:none;background:#2563eb;border-radius:14px;padding:3px 14px;font-size:17px;font-weight:600">%d / %d</span>
<span>%s</span></body></html>`, n, total, html.EscapeString(text))
}

type frame struct {
	img   image.Image
	delay int // hundredths of a second
}

// stack puts the caption bar above the page screenshot.
func stack(top, bottom image.Image) image.Image {
	tb, bb := top.Bounds(), bottom.Bounds()
	w := max(tb.Dx(), bb.Dx())
	out := image.NewRGBA(image.Rect(0, 0, w, tb.Dy()+bb.Dy()))
	draw.Draw(out, image.Rect(0, 0, tb.Dx(), tb.Dy()), top, tb.Min, draw.Src)
	draw.Draw(out, image.Rect(0, tb.Dy(), bb.Dx(), tb.Dy()+bb.Dy()), bottom, bb.Min, draw.Src)
	return out
}

// writeGIF encodes the frames with one palette built from all of them by median cut. Screens
// are flat colours, so the nearest palette colour is used without dithering.
func writeGIF(path string, frames []frame) error {
	hist := map[uint16]int{}
	for _, f := range frames {
		b := f.img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				hist[key15(f.img.At(x, y))]++
			}
		}
	}
	pal := medianCut(hist, 256)
	var lookup [1 << 15]uint8
	for k := range lookup {
		c := color.RGBA{x8(k >> 10), x8(k >> 5 & 31), x8(k & 31), 255}
		lookup[k] = uint8(pal.Index(c))
	}
	g := &gif.GIF{}
	b0 := frames[0].img.Bounds()
	for _, f := range frames {
		p := image.NewPaletted(image.Rect(0, 0, b0.Dx(), b0.Dy()), pal)
		b := f.img.Bounds()
		for y := 0; y < b0.Dy() && y < b.Dy(); y++ {
			for x := 0; x < b0.Dx() && x < b.Dx(); x++ {
				p.Pix[y*p.Stride+x] = lookup[key15(f.img.At(b.Min.X+x, b.Min.Y+y))]
			}
		}
		g.Image = append(g.Image, p)
		g.Delay = append(g.Delay, f.delay)
	}
	tmp := path + ".tmp"
	fh, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := gif.EncodeAll(fh, g); err != nil {
		fh.Close()
		return err
	}
	if err := fh.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// x8 widens a 5-bit channel to 8 bits, so white stays white.
func x8(v int) uint8 { return uint8(v * 255 / 31) }

func key15(c color.Color) uint16 {
	r, g, b, _ := c.RGBA()
	return uint16(r>>11)<<10 | uint16(g>>11)<<5 | uint16(b>>11)
}

// medianCut splits the colour histogram into n boxes, always the box with the most pixels
// along its widest channel, and returns each box's weighted mean colour.
func medianCut(hist map[uint16]int, n int) color.Palette {
	type entry struct {
		c [3]int
		n int
	}
	all := make([]entry, 0, len(hist))
	for k, v := range hist {
		all = append(all, entry{[3]int{int(k >> 10), int(k >> 5 & 31), int(k & 31)}, v})
	}
	boxes := [][]entry{all}
	for len(boxes) < n {
		best, bestN, axis := -1, 0, 0
		for i, bx := range boxes {
			if len(bx) < 2 {
				continue
			}
			lo, hi := [3]int{31, 31, 31}, [3]int{}
			total := 0
			for _, e := range bx {
				for c := range 3 {
					lo[c], hi[c] = min(lo[c], e.c[c]), max(hi[c], e.c[c])
				}
				total += e.n
			}
			if total > bestN {
				a := 0
				for c := 1; c < 3; c++ {
					if hi[c]-lo[c] > hi[a]-lo[a] {
						a = c
					}
				}
				best, bestN, axis = i, total, a
			}
		}
		if best < 0 {
			break
		}
		bx := boxes[best]
		sort.Slice(bx, func(i, j int) bool { return bx[i].c[axis] < bx[j].c[axis] })
		half, acc, cut := bestN/2, 0, 1
		for i, e := range bx {
			acc += e.n
			if acc >= half {
				cut = min(max(i+1, 1), len(bx)-1)
				break
			}
		}
		boxes[best] = bx[:cut]
		boxes = append(boxes, bx[cut:])
	}
	pal := make(color.Palette, 0, len(boxes))
	for _, bx := range boxes {
		var s [3]int
		t := 0
		for _, e := range bx {
			for c := range 3 {
				s[c] += e.c[c] * e.n
			}
			t += e.n
		}
		if t == 0 {
			continue
		}
		pal = append(pal, color.RGBA{x8(s[0] / t), x8(s[1] / t), x8(s[2] / t), 255})
	}
	return pal
}
