package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/artifacts"
)

func newTenantCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "tenant", Short: "Move a local project into a tenant of the Tacten Tune t10 module"}
	var url, target string
	imp := &cobra.Command{
		Use:   "import",
		Short: "Copy this project's store and dataset versions into an empty project of a running module (as a tune:admin; token in FT_TUNE_TOKEN)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			token := os.Getenv("FT_TUNE_TOKEN")
			if token == "" {
				return errors.New("FT_TUNE_TOKEN is not set: a person's token for the module, from someone with tune:admin")
			}
			if url == "" || target == "" {
				return errors.New("--url and --into are required")
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			b, err := a.store.Export(cmd.Context())
			if err != nil {
				return err
			}
			body, ctype, err := importBody(b)
			if err != nil {
				return err
			}
			endpoint := strings.TrimRight(url, "/") + "/v1/projects/" + target + "/import"
			req, err := http.NewRequestWithContext(cmd.Context(), "POST", endpoint, body)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", ctype)
			resp, err := (&http.Client{Timeout: 30 * time.Minute}).Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			var out struct {
				Counts    map[string]int `json:"counts"`
				Unmatched []string       `json:"unmatched_authors"`
				Error     string         `json:"error"`
				Message   string         `json:"message"`
			}
			json.Unmarshal(raw, &out)
			if resp.StatusCode != 200 {
				msg := strings.TrimSpace(out.Message)
				if msg == "" {
					msg = strings.TrimSpace(string(raw))
				}
				return fmt.Errorf("import refused (%d %s): %s", resp.StatusCode, out.Error, msg)
			}
			keys := make([]string, 0, len(out.Counts))
			for k := range out.Counts {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			fmt.Fprintf(a.out, "imported into %s:\n", target)
			for _, k := range keys {
				fmt.Fprintf(a.out, "  %-22s %d\n", k, out.Counts[k])
			}
			if len(out.Unmatched) > 0 {
				fmt.Fprintf(a.out, "authors who aren't members of the tenant (kept, marked imported): %s\n", strings.Join(out.Unmatched, ", "))
			}
			return nil
		},
	}
	imp.Flags().StringVar(&url, "url", "", "the module's address, such as https://tune.example.com")
	imp.Flags().StringVar(&target, "into", "", "the empty project in the tenant to import into")
	cmd.AddCommand(imp)
	return cmd
}

// importBody is the multipart body: the store's bundle, and the dataset versions as a gzipped
// tar of <version>/<file>.
func importBody(bundle any) (io.Reader, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	bj, err := json.Marshal(bundle)
	if err != nil {
		return nil, "", err
	}
	if err := mw.WriteField("bundle", string(bj)); err != nil {
		return nil, "", err
	}
	root := artifacts.Datasets.Rel()
	if st, err := os.Stat(root); err == nil && st.IsDir() {
		part, err := mw.CreateFormFile("datasets", "datasets.tar.gz")
		if err != nil {
			return nil, "", err
		}
		gz := gzip.NewWriter(part)
		tw := tar.NewWriter(gz)
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			if strings.HasPrefix(filepath.Base(filepath.Dir(p)), ".") || strings.Count(rel, string(filepath.Separator)) != 1 {
				return nil // unfinished builds, stray files
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if err := tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Mode: 0o444, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
				return err
			}
			_, err = tw.Write(b)
			return err
		})
		if err == nil {
			err = tw.Close()
		}
		if err == nil {
			err = gz.Close()
		}
		if err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return &buf, mw.FormDataContentType(), nil
}
