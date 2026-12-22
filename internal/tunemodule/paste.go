package tunemodule

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/xiant10/t10-modkit/httpjson"
	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/uploads"
)

// Pasted text becomes an upload, as a file would: the same preview, import and checks.

// MaxPaste is the most text a paste takes; more should be uploaded as a file.
const MaxPaste = 1 << 20

// errPasteTooLarge is a paste over MaxPaste.
var errPasteTooLarge = fmt.Errorf("pasted text can be at most %d MiB; upload it as a file instead", MaxPaste>>20)

// pasteKind is what pasted text is, and the extension that makes it read that way.
type pasteKind struct {
	Key, Ext, En, Zh string
}

var pasteKinds = []pasteKind{
	{"conversations", ".txt", "Conversations (User: and Assistant: turns, --- between conversations)", "对话（以 User: 和 Assistant: 开头的发言，对话之间用 --- 分隔）"},
	{"csv", ".csv", "CSV with a header row", "带表头的 CSV"},
	{"jsonl", ".jsonl", "JSONL, one conversation per line", "JSONL，每行一段对话"},
	{"document", ".md", "A document to generate questions from (Markdown or text)", "用于生成问答的文档（Markdown 或文本）"},
}

func pasteKindOf(key string) (pasteKind, bool) {
	for _, k := range pasteKinds {
		if k.Key == key {
			return k, true
		}
	}
	return pasteKind{}, false
}

// pasteName is the upload's name: the name given, kept to letters, digits, hyphens and
// underscores so it can't name a path, or one from the time, with the kind's extension.
func pasteName(name string, k pasteKind, now time.Time) string {
	name = strings.TrimSpace(name)
	for _, pk := range pasteKinds {
		if strings.EqualFold(path.Ext(name), pk.Ext) {
			name = strings.TrimSuffix(name, path.Ext(name))
			break
		}
	}
	var b strings.Builder
	dash := false
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteRune('-')
			dash = true
		}
	}
	clean := strings.Trim(b.String(), "-_")
	if r := []rune(clean); len(r) > 80 {
		clean = strings.TrimRight(string(r[:80]), "-_")
	}
	if clean == "" {
		clean = "pasted-" + now.UTC().Format("20060102-1504")
	}
	return clean + k.Ext
}

// savePaste stores pasted text as an upload.
func (sc jobScope) savePaste(by, kind, name, text string) (*uploads.Upload, bool, error) {
	k, ok := pasteKindOf(kind)
	if !ok {
		return nil, false, onField("kind", fmt.Errorf("%w: choose what the text is: conversations, csv, jsonl or document", errInvalidInputs))
	}
	if strings.TrimSpace(text) == "" {
		return nil, false, onField("text", fmt.Errorf("%w: paste some text", errInvalidInputs))
	}
	if len(text) > MaxPaste {
		return nil, false, errPasteTooLarge
	}
	return sc.uploads().Save(pasteName(name, k, time.Now()), by, strings.NewReader(text))
}

// receivePaste reads a paste sent as JSON ({name, kind, text}) or as a form.
func receivePaste(w http.ResponseWriter, r *http.Request, sc jobScope, by string) (*uploads.Upload, bool, error) {
	// Room for the text written as JSON (escapes can double it) and the other fields.
	r.Body = http.MaxBytesReader(w, r.Body, 2*MaxPaste+64<<10)
	var in struct{ Name, Kind, Text string }
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, false, pasteReadError(err)
		}
	} else {
		if err := r.ParseForm(); err != nil {
			return nil, false, pasteReadError(err)
		}
		in.Name, in.Kind, in.Text = r.PostForm.Get("name"), r.PostForm.Get("kind"), r.PostForm.Get("text")
	}
	in.Text = strings.ReplaceAll(in.Text, "\r\n", "\n") // browsers send text areas with CRLF
	return sc.savePaste(by, in.Kind, in.Name, in.Text)
}

func pasteReadError(err error) error {
	var over *http.MaxBytesError
	if errors.As(err, &over) {
		return errPasteTooLarge
	}
	return fmt.Errorf("%w: %v", errBadRequest, err)
}

// isPaste reports whether an upload request carries pasted text instead of a file.
func isPaste(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
}

func pasteError(w http.ResponseWriter, err error) {
	if errors.Is(err, errPasteTooLarge) {
		httpjson.Error(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
		return
	}
	if errors.Is(err, errInvalidInputs) {
		jobError(w, err)
		return
	}
	uploadError(w, err)
}

// uploadsPaste is the Uploads page's paste box.
func (s *Server) uploadsPaste(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name) + "/uploads"
	u, existed, err := receivePaste(w, r, sc, q.Author.Name)
	switch {
	case errors.Is(err, errPasteTooLarge):
		redirect(w, r, base, "error", v.T("Pasted text can be at most 1 MiB. Save it as a file and upload it instead.", "粘贴的文本最多 1 MiB。请将其保存为文件后上传。"))
		return
	case err != nil:
		redirect(w, r, base, "error", strings.TrimPrefix(err.Error(), errInvalidInputs.Error()+": "))
		return
	}
	notice := v.T("Saved. Check how it will be read, then import it.", "已保存。请检查读取结果，然后导入。")
	if existed {
		notice = v.T("This project already has this text.", "该项目已有这段文本。")
	}
	redirect(w, r, base+"/"+u.ID, "notice", notice)
}

// pasteChoices are the kinds for the paste box, in the page's language.
func pasteChoices(v module.View) []option {
	var out []option
	for _, k := range pasteKinds {
		out = append(out, option{Value: k.Key, Label: v.T(k.En, k.Zh)})
	}
	return out
}
