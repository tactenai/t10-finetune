package reviewapp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"t10-finetune/internal/ops"
	"t10-finetune/internal/sourcing"
)

// MaxUpload caps an uploaded file, and the whole upload form with it.
const MaxUpload = 64 << 20

// uploadDir is where uploads are kept, by content: data/uploads/<sha256>.<ext>.
const uploadDir = "data/uploads"

// importExts are the extensions an import may have; anything else is refused before reading.
var importExts = map[string]bool{".jsonl": true, ".json": true, ".csv": true, ".txt": true, ".md": true}

// saveUpload writes a form's file to data/uploads/<sha256>.<ext> in the project's folder and
// returns that path, relative to the folder, and the hash. The same content is kept once.
func (s *Server) saveUpload(fh *multipart.FileHeader, exts map[string]bool) (rel, sum string, err error) {
	ext := strings.ToLower(filepath.Ext(fh.Filename))
	if !exts[ext] {
		return "", "", fmt.Errorf("%s: a %q file can't be imported", fh.Filename, ext)
	}
	if fh.Size > MaxUpload {
		return "", "", fmt.Errorf("%s is over the %d MB upload limit", fh.Filename, MaxUpload>>20)
	}
	f, err := fh.Open()
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	dir := s.in(uploadDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(f, MaxUpload+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", "", err
	}
	if n > MaxUpload {
		return "", "", fmt.Errorf("%s is over the %d MB upload limit", fh.Filename, MaxUpload>>20)
	}
	sum = hex.EncodeToString(h.Sum(nil))
	rel = filepath.ToSlash(filepath.Join(uploadDir, sum+ext))
	if err := os.Rename(tmp.Name(), s.in(rel)); err != nil {
		return "", "", err
	}
	return rel, sum, nil
}

// opImport imports an uploaded file as draft records, as `ft source import` does for a file in
// the project's folder. The records' provenance names the kept upload, whose name is its hash.
func (s *Server) opImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxUpload+1<<20) // the local guard has read it already
	var out bytes.Buffer
	res := opResult{Title: "Import records", Command: "ft source import"}
	fail := func(err error) { s.result(w, r, res, &out, err) }
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			fail(fmt.Errorf("the upload is over the %d MB limit; nothing was imported", MaxUpload>>20))
			return
		}
		fail(fmt.Errorf("read the upload: %w", err))
		return
	}
	defer r.MultipartForm.RemoveAll()
	files := r.MultipartForm.File["file"]
	if len(files) != 1 {
		fail(errors.New("choose one file to import"))
		return
	}
	m := sourcing.Mapping{
		Format: r.FormValue("format"), Category: r.FormValue("category"),
		Harness: r.FormValue("harness"), HarnessVersion: r.FormValue("harness_version"),
		MessagesField: r.FormValue("messages_field"), SystemField: r.FormValue("system_field"),
		UserField: r.FormValue("user_field"), AssistantField: r.FormValue("assistant_field"),
		CategoryField: r.FormValue("category_field"),
	}
	if tf := r.MultipartForm.File["tools"]; len(tf) == 1 {
		rel, _, err := s.saveUpload(tf[0], map[string]bool{".json": true})
		if err != nil {
			fail(err)
			return
		}
		m.ToolsFile = s.in(rel)
	}
	rel, sum, err := s.saveUpload(files[0], importExts)
	if err != nil {
		fail(err)
		return
	}
	fmt.Fprintf(&out, "%s kept as %s (sha256 %s)\n", files[0].Filename, rel, sum)
	res.Command = "ft source import " + rel
	if m.Format != "" {
		res.Command += " --format " + m.Format
	}
	reps, err := ops.ImportFiles(r.Context(), s.actionEnv(r, &out), []string{s.in(rel)}, m)
	for _, rep := range reps {
		if len(rep.Created) > 0 {
			res.Links = append(res.Links, link{fmt.Sprintf("%d new drafts", len(rep.Created)), s.Base + "/records?state=draft"})
		}
	}
	s.result(w, r, res, &out, err)
}
