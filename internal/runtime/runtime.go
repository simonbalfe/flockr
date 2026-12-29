package runtime

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simonbalfe/flockr/internal/api"
	"github.com/simonbalfe/flockr/internal/auth"
	"github.com/simonbalfe/flockr/internal/objvfs"
	"github.com/simonbalfe/flockr/pkg/codemode"
	"github.com/simonbalfe/flockr/pkg/db"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/docs"
	"github.com/simonbalfe/flockr/pkg/sandbox"
	"github.com/simonbalfe/flockr/pkg/secrets"
	"github.com/simonbalfe/flockr/pkg/telemetry"
)

type App struct {
	PGPool          *pgxpool.Pool
	PG              *sqlcgen.Queries
	Server          *api.Server
	Secrets         *secrets.Store
	ParquetExporter *telemetry.ParquetExporter
	Sandbox         sandbox.Provider
	Auth            *auth.Manager
	StorageMode     string
}

func defaultSandbox(sessionDir string) sandbox.Provider {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("CLANKR_SANDBOX")))
	if mode == "sbx" || (mode == "" && sandbox.ResolveSBXKey() != "") {
		return sandbox.NewSBX(os.Getenv("SBX_API_URL"), "", os.Getenv("CLANKR_SANDBOX_IMAGE"))
	}
	return sandbox.NewDocker(filepath.Join(filepath.Dir(sessionDir), "workspaces"), os.Getenv("CLANKR_SANDBOX_IMAGE"))
}

func Open(ctx context.Context) (*App, error) {
	http.DefaultTransport = api.GuardReadOnlyRepos(http.DefaultTransport)
	sessionDir := EnvOr("CLANKR_SESSIONS", "data/sessions")
	piBin := EnvOr("PI_BIN", "pi")
	dbURL := os.Getenv("DATABASE_URL")

	storageMode := "none"
	s3Endpoint := os.Getenv("S3_ENDPOINT")
	if s3Endpoint == "" && os.Getenv("R2_ACCOUNT_ID") != "" {
		s3Endpoint = fmt.Sprintf("https://%s.r2.cloudflarestorage.com", os.Getenv("R2_ACCOUNT_ID"))
	}
	s3Bucket := EnvOr("S3_BUCKET", os.Getenv("R2_BUCKET_NAME"))
	s3Access := EnvOr("S3_ACCESS_KEY_ID", os.Getenv("R2_ACCESS_KEY_ID"))
	s3Secret := EnvOr("S3_SECRET_ACCESS_KEY", os.Getenv("R2_SECRET_ACCESS_KEY"))

	var blobStore objvfs.StreamStore
	var otelStore objvfs.ObjectStore
	var cacheStore objvfs.CacheObjectStore
	if s3Endpoint != "" && s3Bucket != "" && s3Access != "" && s3Secret != "" {
		s3Store := objvfs.NewS3Store(objvfs.S3Config{
			Endpoint:        s3Endpoint,
			Bucket:          s3Bucket,
			Region:          EnvOr("S3_REGION", "auto"),
			AccessKeyID:     s3Access,
			SecretAccessKey: s3Secret,
		})
		blobStore = s3Store
		otelStore = s3Store
		cacheStore = s3Store
		if releasesBucket := os.Getenv("R2_RELEASES_BUCKET"); releasesBucket != "" && releasesBucket != s3Bucket {
			blobStore = objvfs.NewS3Store(objvfs.S3Config{
				Endpoint:        s3Endpoint,
				Bucket:          releasesBucket,
				Region:          EnvOr("S3_REGION", "auto"),
				AccessKeyID:     s3Access,
				SecretAccessKey: s3Secret,
			})
		}
	}

	sbx := defaultSandbox(sessionDir)

	var pgPool *pgxpool.Pool
	var pgQueries *sqlcgen.Queries
	var parquetExporter *telemetry.ParquetExporter
	if dbURL != "" {
		pool, err := db.OpenAndMigrate(ctx, dbURL)
		if err != nil {
			return nil, fmt.Errorf("postgres migrate: %w", err)
		}
		if _, err := docs.SettleSkillVersions(ctx, pool); err != nil {
			pool.Close()
			return nil, fmt.Errorf("settle skill versions: %w", err)
		}
		pgPool = pool
		pgQueries = sqlcgen.New(pool)
		storageMode = "postgres+goose"
		if otelStore != nil {
			parquetExporter = telemetry.NewParquetExporter(pgPool, otelStore)
		}
	}

	secStore := secrets.NewStore()
	go func() {
		_, _ = secStore.Sync(context.Background())
	}()

	authMgr := auth.NewManager(piBin)
	srv := &api.Server{
		PGPool:          pgPool,
		PG:              pgQueries,
		Secrets:         secStore,
		ParquetExporter: parquetExporter,
		Sandbox:         sbx,
		Auth:            authMgr,
		BlobStore:       blobStore,
		CacheStore:      cacheStore,
	}
	if dbURL != "" {
		if err := srv.InitDBOS(ctx, dbURL); err != nil {
			pgPool.Close()
			return nil, fmt.Errorf("dbos init: %w", err)
		}
		srv.StartBoardMonitor(ctx)
		if parquetExporter != nil {
			parquetExporter.Start(ctx)
		}
	}

	return &App{
		PGPool:          pgPool,
		PG:              pgQueries,
		Server:          srv,
		Secrets:         secStore,
		ParquetExporter: parquetExporter,
		Sandbox:         sbx,
		Auth:            authMgr,
		StorageMode:     storageMode,
	}, nil
}

func (a *App) Handler(staticDir string) http.Handler {
	a.Server.StaticDir = staticDir
	return a.Server.Handler()
}

func (a *App) WebhookHandler() http.Handler {
	return a.Server.WebhookOnlyHandler()
}

func (a *App) Close() {
	defer codemode.Shutdown()
	if a.Server != nil {
		a.Server.StopBoardMonitor()
		a.Server.ShutdownDBOS(10 * time.Second)
	}
	if a.ParquetExporter != nil {
		a.ParquetExporter.Stop(15 * time.Second)
	}
	if a.PGPool != nil {
		a.PGPool.Close()
	}
}

func EnvOr(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}
