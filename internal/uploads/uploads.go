// Package uploads keeps the files people upload to a project: source data to import and
// documents to generate from. A file is stored under its content's SHA-256, which is its ID,
// beside a small JSON file of details; the name it came with is only a label.
package uploads

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxSize is the largest file taken.
const MaxSize = 64 << 20

var (
	ErrNotFound = errors.New("no such upload")
	ErrTooLarge = fmt.Errorf("the file is larger than %d MB", MaxSize>>20)
	ErrNotText  = errors.New("the file isn't UTF-8 text; from Excel, save it as \"CSV UTF-8\"")
	ErrEmpty    = errors.New("the file is empty")
)

// Upload is one file's details.
type Upload struct {
	ID      string    `json:"id"` // the content's SHA-256, in hex
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
	Imports []Import  `json:"imports,omitempty"`
}

// Import is one time the file was imported. It is written when the import starts, so one that
// was cut short still shows, with Done false.
type Import struct {
	At      time.Time `json:"at"`
	By      string    `json:"by"`
	Added   int       `json:"added"`
	Skipped int       `json:"skipped"`
	Done    bool      `json:"done"`
}

// LastImport is the latest import that added records or may have, or nil.
func (u *Upload) LastImport() *Import {
	for i := len(u.Imports) - 1; i >= 0; i-- {
		if u.Imports[i].Added > 0 || !u.Imports[i].Done {
			return &u.Imports[i]
		}
	}
	return nil
}

// Dir is a project's folder of uploads.
type Dir string

var validID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (d Dir) details(id string) string { return filepath.Join(string(d), id+".json") }

// Path is where an upload's content is, for an ID that Get found.
func (d Dir) Path(id string) string { return filepath.Join(string(d), id) }

// Save stores what r holds. When the project already has the same content, the upload it has
// is returned with existed true.
func (d Dir) Save(name, by string, r io.Reader) (u *Upload, existed bool, err error) {
	if err := os.MkdirAll(string(d), 0o755); err != nil {
		return nil, false, err
	}
	tmp, err := os.CreateTemp(string(d), ".upload-*")
	if err != nil {
		return nil, false, err
	}
	defer os.Remove(tmp.Name()) // gone already once renamed
	defer tmp.Close()
	h, text := sha256.New(), &textCheck{}
	n, err := io.Copy(io.MultiWriter(tmp, h, text), io.LimitReader(r, MaxSize+1))
	switch {
	case err != nil && !errors.Is(err, ErrNotText):
		return nil, false, err
	case n > MaxSize:
		return nil, false, ErrTooLarge
	case err != nil || len(text.rest) > 0:
		return nil, false, ErrNotText
	case n == 0:
		return nil, false, ErrEmpty
	}
	id := hex.EncodeToString(h.Sum(nil))
	if u, err := d.Get(id); err == nil {
		return u, true, nil
	}
	if err := tmp.Close(); err != nil {
		return nil, false, err
	}
	if err := os.Rename(tmp.Name(), d.Path(id)); err != nil {
		return nil, false, err
	}
	u = &Upload{ID: id, Name: label(name), Size: n, By: by, At: time.Now().UTC()}
	return u, false, d.write(u)
}

func (d Dir) write(u *Upload) error {
	b, err := json.Marshal(u)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(string(d), ".details-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), d.details(u.ID))
}

// Get is one upload's details.
func (d Dir) Get(id string) (*Upload, error) {
	if !validID.MatchString(id) {
		return nil, ErrNotFound
	}
	if _, err := os.Stat(d.Path(id)); err != nil {
		return nil, ErrNotFound
	}
	b, err := os.ReadFile(d.details(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var u Upload
	if err := json.Unmarshal(b, &u); err != nil {
		return nil, fmt.Errorf("upload %s: %w", id, err)
	}
	u.ID = id
	return &u, nil
}

// Open opens an upload's content.
func (d Dir) Open(id string) (*Upload, *os.File, error) {
	u, err := d.Get(id)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(d.Path(id))
	return u, f, err
}

// List is every upload, newest first.
func (d Dir) List() ([]*Upload, error) {
	es, err := os.ReadDir(string(d))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Upload
	for _, e := range es {
		u, err := d.Get(e.Name())
		if errors.Is(err, ErrNotFound) {
			continue // a details or temporary file
		}
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out, nil
}

// Delete removes an upload. Records imported from it stay.
func (d Dir) Delete(id string) error {
	if _, err := d.Get(id); err != nil {
		return err
	}
	return errors.Join(os.Remove(d.Path(id)), os.Remove(d.details(id)))
}

// StartImport notes that an import of the upload began, and returns what notes its end.
func (d Dir) StartImport(id, by string) (finish func(added, skipped int) error, err error) {
	u, err := d.Get(id)
	if err != nil {
		return nil, err
	}
	at := len(u.Imports)
	u.Imports = append(u.Imports, Import{At: time.Now().UTC(), By: by})
	if err := d.write(u); err != nil {
		return nil, err
	}
	return func(added, skipped int) error {
		if _, err := os.Stat(d.Path(id)); err != nil {
			return nil // deleted meanwhile
		}
		x := &u.Imports[at]
		x.Added, x.Skipped, x.Done = added, skipped, true
		return d.write(u)
	}, nil
}

// label is a file's name without any folders or control characters, for showing.
func label(name string) string {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, name))
	if r := []rune(name); len(r) > 200 {
		name = string(r[:100]) + "…" + string(r[len(r)-99:]) // keep the extension
	}
	if name == "" || name == "." || name == ".." || name == "/" {
		return "upload"
	}
	return name
}

// textCheck refuses what isn't UTF-8 text as it is written.
type textCheck struct{ rest []byte }

func (t *textCheck) Write(p []byte) (int, error) {
	b := append(t.rest, p...)
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size <= 1 {
			if !utf8.FullRune(b) {
				break // the rest of it is in the next write
			}
			return 0, ErrNotText
		}
		if r == 0 {
			return 0, ErrNotText
		}
		b = b[size:]
	}
	t.rest = append([]byte(nil), b...)
	return len(p), nil
}
