// Command t10-tune is Tacten Tune's t10 module service. With the argument `worker` it runs
// the job worker instead. Its settings come from the t10 project's standard module wiring
// (DATABASE_URL, AUTH_*, TUNE_PUBLIC_URL) and modules/tune/config/.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/tunemodule"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	// Checked before anything connects, so a misconfigured stack fails at once.
	access, err := module.NewAccess(tunemodule.ModuleID, tunemodule.Service)
	if err != nil {
		return err
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is not set")
	}
	root, err := curation.OpenPostgresRetry(ctx, url, log.Printf)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := tunemodule.Migrate(ctx, root); err != nil {
		return err
	}
	if os.Getenv("T10_STANDALONE") != "" {
		if err := tunemodule.SeedStandalone(ctx, root); err != nil {
			return fmt.Errorf("standalone example data: %w", err)
		}
	}
	files := artifacts.Volume{Root: cmp.Or(os.Getenv("TUNE_ARTIFACT_ROOT"), "/var/lib/t10-tune")}

	if len(args) > 0 && args[0] == "worker" {
		host, _ := os.Hostname()
		w := &tunemodule.Worker{Root: root, Files: files, ID: host, Logf: log.Printf}
		if svc, ok := access.(module.Service); ok {
			w.Tokens = svc.ServiceToken
		}
		log.Printf("t10-tune worker %s: running jobs", host)
		return w.Run(ctx)
	}
	s := tunemodule.New(root, files, access, os.Getenv("TUNE_PUBLIC_URL"))
	addr := cmp.Or(os.Getenv("LISTEN_ADDR"), ":18120")
	srv := &http.Server{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	log.Printf("t10-tune listening on %s", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
