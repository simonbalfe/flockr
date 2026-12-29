package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/simonbalfe/flockr/internal/api"
	"github.com/simonbalfe/flockr/internal/runtime"
	"github.com/simonbalfe/flockr/pkg/db"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/docs"
)

func main() {
	dumpOpenAPI := flag.Bool("openapi", false, "")
	importDocsDir := flag.String("import-docs", "", "")
	importPrefix := flag.String("import-prefix", "skills", "")
	importGroup := flag.String("import-group", "global", "")
	flag.Parse()
	if *dumpOpenAPI {
		raw, err := api.OpenAPISpecJSON()
		if err != nil {
			log.Fatal(err)
		}
		_, _ = os.Stdout.Write(append(raw, '\n'))
		return
	}
	if *importDocsDir != "" {
		dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
		if dbURL == "" {
			log.Fatal("DATABASE_URL is required for --import-docs")
		}
		pool, err := db.OpenAndMigrate(context.Background(), dbURL)
		if err != nil {
			log.Fatal(err)
		}
		defer pool.Close()
		n, err := docs.ImportDir(context.Background(), sqlcgen.New(pool), *importDocsDir, *importPrefix, *importGroup, "simon")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("imported %d markdown files into core.docs (group=%s, prefix=%s)\n", n, *importGroup, *importPrefix)
		return
	}

	app, err := runtime.Open(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	defer app.Close()

	host := runtime.EnvOr("HOST", "127.0.0.1")
	port := runtime.EnvOr("PORT", "8787")
	srv := &http.Server{
		Addr:    host + ":" + port,
		Handler: app.Handler(runtime.EnvOr("CLANKR_WEB_DIR", "web/dist")),
	}

	var hookSrv *http.Server
	if hookPort := strings.TrimSpace(os.Getenv("WEBHOOK_PORT")); hookPort != "" {
		hookSrv = &http.Server{
			Addr:    host + ":" + hookPort,
			Handler: app.WebhookHandler(),
		}
		go func() {
			log.Printf("clankr webhook-only listener on http://%s", hookSrv.Addr)
			if err := hookSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Fatal(err)
			}
		}()
	}

	var tracesSrv *http.Server
	if tracesPort := strings.TrimSpace(os.Getenv("TRACES_PORT")); tracesPort != "" {
		tracesSrv = &http.Server{
			Addr:              host + ":" + tracesPort,
			Handler:           app.Server.TracesOnlyHandler(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       time.Minute,
		}
		go func() {
			log.Printf("clankr traces-only listener on http://%s", tracesSrv.Addr)
			if err := tracesSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Fatal(err)
			}
		}()
	}

	go func() {
		log.Printf("clankr listening on http://%s (storage=%s)", srv.Addr, app.StorageMode)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	if hookSrv != nil {
		_ = hookSrv.Close()
	}
	if tracesSrv != nil {
		_ = tracesSrv.Close()
	}
	_ = srv.Close()
}
