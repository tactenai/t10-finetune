package uploads

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func files(t *testing.T, d Dir) []string {
	t.Helper()
	es, err := os.ReadDir(string(d))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestSaveUsesTheNameOnlyAsALabel(t *testing.T) {
	root := t.TempDir()
	d := Dir(filepath.Join(root, "data", "sources"))
	for in, want := range map[string]string{
		"../../configs/quality.yaml": "quality.yaml", `C:\files\faq.csv`: "faq.csv", "..": "upload", "": "upload",
		"a\x00b\n.csv": "ab.csv", "问答.csv": "问答.csv", strings.Repeat("x", 500) + ".csv": strings.Repeat("x", 100) + "…" + strings.Repeat("x", 95) + ".csv",
	} {
		u, existed, err := d.Save(in, "usr_o", strings.NewReader("content of "+in+"-"+strings.ReplaceAll(in, "\x00", "0")))
		if strings.Contains(in, "\x00") { // its content held the byte too
			u, existed, err = d.Save(in, "usr_o", strings.NewReader("clean"))
		}
		if err != nil || existed || u.Name != want {
			t.Errorf("%q: %+v %v %v", in, u, existed, err)
		}
	}
	if es, _ := os.ReadDir(root); len(es) != 1 {
		t.Fatalf("something was written outside: %v", es)
	}
}

func TestSameContentIsKeptOnce(t *testing.T) {
	d := Dir(t.TempDir())
	a, _, err := d.Save("faq.csv", "usr_o", strings.NewReader("q,a\n"))
	if err != nil {
		t.Fatal(err)
	}
	finish, err := d.StartImport(a.ID, "usr_o")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Get(a.ID); got.LastImport() == nil || got.LastImport().Done {
		t.Fatal("an import that was cut short doesn't show")
	}
	if err := finish(3, 1); err != nil {
		t.Fatal(err)
	}
	b, existed, err := d.Save("copy.csv", "usr_p", strings.NewReader("q,a\n"))
	if err != nil || !existed || b.ID != a.ID || b.Name != "faq.csv" || b.LastImport().Added != 3 {
		t.Fatalf("%+v %v %v", b, existed, err)
	}
	// Another project keeps its own.
	other := Dir(t.TempDir())
	if _, err := other.Get(a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("another project sees it")
	}
	if _, existed, _ := other.Save("faq.csv", "x", strings.NewReader("q,a\n")); existed {
		t.Fatal("another project's copy counted")
	}
	if err := d.Delete(a.ID); err != nil || len(files(t, d)) != 0 {
		t.Fatalf("delete: %v, left %v", err, files(t, d))
	}
}

func TestRefusedFilesLeaveNothing(t *testing.T) {
	d := Dir(t.TempDir())
	big := io.LimitReader(zeros('a'), MaxSize+1)
	for name, c := range map[string]struct {
		r    io.Reader
		want error
	}{
		"too large": {big, ErrTooLarge},
		"gbk":       {bytes.NewReader([]byte{0xce, 0xca, 0xcc, 0xe2, ',', 'a'}), ErrNotText},
		"zip":       {strings.NewReader("PK\x03\x04\x00\x00"), ErrNotText},
		"cut":       {bytes.NewReader([]byte("问")[:2]), ErrNotText},
		"empty":     {strings.NewReader(""), ErrEmpty},
		"broken":    {iotest.ErrReader(io.ErrUnexpectedEOF), io.ErrUnexpectedEOF},
	} {
		if _, _, err := d.Save("f", "u", c.r); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if left := files(t, d); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if u, _, err := d.Save("exact", "u", io.LimitReader(zeros('a'), MaxSize)); err != nil || u.Size != MaxSize {
		t.Fatalf("a file of exactly the limit: %v", err)
	}
	// Characters split across reads are still text.
	if _, _, err := d.Save("split", "u", iotest.OneByteReader(strings.NewReader("问题,答案\n"))); err != nil {
		t.Fatal(err)
	}
}

type zeros byte

func (z zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(z)
	}
	return len(p), nil
}

func TestIDsCannotBePaths(t *testing.T) {
	d := Dir(filepath.Join(t.TempDir(), "sources"))
	os.MkdirAll(string(d), 0o755)
	os.WriteFile(filepath.Join(filepath.Dir(string(d)), "secret"), []byte("s"), 0o644)
	for _, id := range []string{"../secret", "", ".", strings.Repeat("A", 64), strings.Repeat("a", 63) + "/"} {
		if _, err := d.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %v", id, err)
		}
		if err := d.Delete(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("delete %q: %v", id, err)
		}
	}
}
