package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/simonbalfe/flockr/internal/objvfs"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const (
	depsCachePresignGetTTL = 5 * time.Minute
	depsCachePresignPutTTL = 10 * time.Minute
	depsCacheInstallCap    = 180 * time.Second
	depsCacheRestoreCap    = 90 * time.Second
	depsCacheUploadCap     = 240 * time.Second
	depsCacheKeyPrefix     = "sandbox-cache/"
	sandboxNPMGlobalPrefix  = "/root/.local/npm-global"
	sandboxNPMPathExport    = `export PATH="/usr/local/go/bin:/root/go/bin:/root/.bun/bin:/root/.local/npm-global/bin:$PATH"`
	sandboxDefaultGoVer     = "1.26.12"
	sandboxGoInstallCap     = 120 * time.Second
	sandboxBaseToolsCap     = 120 * time.Second
)

type depsCacheOptions struct {
	Fresh bool
	Tag   string
}

type depsCacheResult struct {
	Status         string
	Key            string
	PackageManager string
	Warning        string
	Duration       time.Duration
}

type nodeDepsSpec struct {
	PackageManager string
	Lockfile       string
	PnpmVersion    string
	Hash           string
	CacheKey       string
}

func (s *Server) cacheObjectStore() objvfs.CacheObjectStore {
	if s.CacheStore != nil {
		return s.CacheStore
	}
	if cs, ok := s.BlobStore.(objvfs.CacheObjectStore); ok {
		return cs
	}
	return nil
}

func sanitizeCacheSegment(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return "default"
	}
	return out
}

func parsePackageManagerVersion(repoDir, pm string) string {
	raw, err := os.ReadFile(filepath.Join(repoDir, "package.json"))
	if err != nil {
		return ""
	}
	var pkg struct {
		PackageManager string `json:"packageManager"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return ""
	}
	v := strings.TrimSpace(pkg.PackageManager)
	prefix := pm + "@"
	if !strings.HasPrefix(v, prefix) {
		return ""
	}
	ver := strings.TrimPrefix(v, prefix)
	if idx := strings.IndexByte(ver, '+'); idx >= 0 {
		ver = ver[:idx]
	}
	ver = strings.TrimSpace(ver)
	if ver == "" || len(ver) > 32 {
		return ""
	}
	for _, r := range ver {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '.' || r == '-') {
			return ""
		}
	}
	return ver
}

func detectNodeDepsSpec(repoDir, owner, repo, tag string) *nodeDepsSpec {
	candidates := []struct {
		lockfile string
		pm       string
	}{
		{lockfile: "pnpm-lock.yaml", pm: "pnpm"},
		{lockfile: "package-lock.json", pm: "npm"},
		{lockfile: "bun.lock", pm: "bun"},
		{lockfile: "bun.lockb", pm: "bun"},
		{lockfile: "yarn.lock", pm: "yarn"},
	}

	var chosenLock, chosenPM string
	var lockBytes []byte
	for _, c := range candidates {
		raw, err := os.ReadFile(filepath.Join(repoDir, c.lockfile))
		if err == nil {
			chosenLock = c.lockfile
			chosenPM = c.pm
			lockBytes = raw
			break
		}
	}
	if chosenPM == "" {
		return nil
	}

	h := sha256.New()
	_, _ = h.Write([]byte("pm:" + chosenPM + "\n"))
	_, _ = h.Write(lockBytes)
	if chosenPM == "pnpm" {
		if wsBytes, err := os.ReadFile(filepath.Join(repoDir, "pnpm-workspace.yaml")); err == nil {
			_, _ = h.Write([]byte("\n---pnpm-workspace.yaml---\n"))
			_, _ = h.Write(wsBytes)
		}
	}
	shortHash := hex.EncodeToString(h.Sum(nil))[:16]

	safeOwner := sanitizeCacheSegment(owner)
	safeRepo := sanitizeCacheSegment(repo)
	suffix := ""
	if cleanTag := strings.TrimSpace(tag); cleanTag != "" {
		suffix = "-" + sanitizeCacheSegment(cleanTag)
	}
	cacheKey := fmt.Sprintf("%s%s/%s/node-linux-x64-%s-%s%s.tar.gz", depsCacheKeyPrefix, safeOwner, safeRepo, chosenPM, shortHash, suffix)

	spec := &nodeDepsSpec{
		PackageManager: chosenPM,
		Lockfile:       chosenLock,
		Hash:           shortHash,
		CacheKey:       cacheKey,
	}
	if chosenPM == "pnpm" {
		spec.PnpmVersion = parsePackageManagerVersion(repoDir, "pnpm")
	}
	return spec
}

func buildEnsurePMCommand(repoDir string, spec *nodeDepsSpec) string {
	switch spec.PackageManager {
	case "pnpm":
		pkg := "pnpm"
		if spec.PnpmVersion != "" {
			pkg = "pnpm@" + spec.PnpmVersion
		}
		binPath := repoDir + "/node_modules/.bin/pnpm"
		return fmt.Sprintf(
			"%s; PM_PREFIX=%s; mkdir -p \"$PM_PREFIX/bin\" /var/tmp; "+
				"if command -v pnpm >/dev/null 2>&1; then true; "+
				"elif [ -x %s ]; then ln -sf %s \"$PM_PREFIX/bin/pnpm\"; if [ -w /usr/local/bin ]; then ln -sf \"$PM_PREFIX/bin/pnpm\" /usr/local/bin/pnpm; fi; "+
				"else (TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=512 npm i -g --prefix \"$PM_PREFIX\" --cache /var/tmp/flockr-npm-pm-cache --no-audit --no-fund %s || TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=512 npm i -g --prefix \"$PM_PREFIX\" --cache /var/tmp/flockr-npm-pm-cache --no-audit --no-fund pnpm); rc=$?; rm -rf /var/tmp/flockr-npm-pm-cache; "+
				"if [ \"$rc\" -eq 0 ] && [ -x \"$PM_PREFIX/bin/pnpm\" ] && [ -w /usr/local/bin ]; then ln -sf \"$PM_PREFIX/bin/pnpm\" /usr/local/bin/pnpm; fi; exit $rc; fi",
			sandboxNPMPathExport,
			quotePOSIXArg(sandboxNPMGlobalPrefix),
			quotePOSIXArg(binPath),
			quotePOSIXArg(binPath),
			quotePOSIXArg(pkg),
		)
	case "bun":
		return fmt.Sprintf(
			"%s; PM_PREFIX=%s; mkdir -p \"$PM_PREFIX/bin\" /var/tmp; "+
				"if command -v bun >/dev/null 2>&1; then true; "+
				"else TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=512 npm i -g --prefix \"$PM_PREFIX\" --cache /var/tmp/flockr-npm-pm-cache --no-audit --no-fund bun; rc=$?; rm -rf /var/tmp/flockr-npm-pm-cache; "+
				"if [ \"$rc\" -eq 0 ] && [ -x \"$PM_PREFIX/bin/bun\" ] && [ -w /usr/local/bin ]; then ln -sf \"$PM_PREFIX/bin/bun\" /usr/local/bin/bun; fi; exit $rc; fi",
			sandboxNPMPathExport,
			quotePOSIXArg(sandboxNPMGlobalPrefix),
		)
	case "yarn":
		return fmt.Sprintf(
			"%s; PM_PREFIX=%s; mkdir -p \"$PM_PREFIX/bin\" /var/tmp; "+
				"if command -v yarn >/dev/null 2>&1; then true; "+
				"else TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=512 npm i -g --prefix \"$PM_PREFIX\" --cache /var/tmp/flockr-npm-pm-cache --no-audit --no-fund yarn; rc=$?; rm -rf /var/tmp/flockr-npm-pm-cache; "+
				"if [ \"$rc\" -eq 0 ] && [ -x \"$PM_PREFIX/bin/yarn\" ] && [ -w /usr/local/bin ]; then ln -sf \"$PM_PREFIX/bin/yarn\" /usr/local/bin/yarn; fi; exit $rc; fi",
			sandboxNPMPathExport,
			quotePOSIXArg(sandboxNPMGlobalPrefix),
		)
	default:
		return ""
	}
}

func buildWarmRestoreCommand(repo string, spec *nodeDepsSpec, getURL string) string {
	repoDir := "/workspace/" + repo
	cmd := fmt.Sprintf("mkdir -p %s && curl -fsSL %s | tar -xz -C %s",
		quotePOSIXArg(repoDir),
		quotePOSIXArg(getURL),
		quotePOSIXArg(repoDir),
	)
	if ensurePM := buildEnsurePMCommand(repoDir, spec); ensurePM != "" {
		cmd += " && (" + ensurePM + " >/dev/null 2>&1 || true)"
	}
	return cmd
}

func buildColdInstallCommand(repo string, spec *nodeDepsSpec) string {
	repoDir := "/workspace/" + repo
	switch spec.PackageManager {
	case "pnpm":
		ensurePM := buildEnsurePMCommand(repoDir, spec)
		return fmt.Sprintf(
			"%s && mkdir -p /var/tmp && cd %s && (%s) && CI=true TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=512 pnpm install --frozen-lockfile --ignore-scripts --network-concurrency=4 --child-concurrency=2 --store-dir /var/tmp/flockr-pnpm-store; rc=$?; rm -rf /var/tmp/flockr-pnpm-store; exit $rc",
			sandboxNPMPathExport,
			quotePOSIXArg(repoDir),
			ensurePM,
		)
	case "npm":
		return fmt.Sprintf(
			"%s && mkdir -p /var/tmp && cd %s && CI=true TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=512 npm ci --ignore-scripts --cache /var/tmp/flockr-npm-cache --no-audit --no-fund; rc=$?; rm -rf /var/tmp/flockr-npm-cache; exit $rc",
			sandboxNPMPathExport,
			quotePOSIXArg(repoDir),
		)
	case "bun":
		ensurePM := buildEnsurePMCommand(repoDir, spec)
		return fmt.Sprintf(
			"%s && mkdir -p /var/tmp && cd %s && (%s) && CI=true TMPDIR=/var/tmp bun install --frozen-lockfile --ignore-scripts",
			sandboxNPMPathExport,
			quotePOSIXArg(repoDir),
			ensurePM,
		)
	case "yarn":
		ensurePM := buildEnsurePMCommand(repoDir, spec)
		return fmt.Sprintf(
			"%s && mkdir -p /var/tmp && cd %s && (%s) && CI=true TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=512 yarn install --frozen-lockfile --ignore-scripts --cache-folder /var/tmp/flockr-yarn-cache; rc=$?; rm -rf /var/tmp/flockr-yarn-cache; exit $rc",
			sandboxNPMPathExport,
			quotePOSIXArg(repoDir),
			ensurePM,
		)
	default:
		return ""
	}
}

func buildPackAndUploadCommand(repo, putURL string) string {
	repoDir := "/workspace/" + repo
	return fmt.Sprintf(
		"mkdir -p /var/tmp && cd %s && tmp_list=\"/var/tmp/.flockr-nm-list-$$\" && tmp_tar=\"/var/tmp/.flockr-nm-cache-$$.tar.gz\" && trap 'rm -f \"$tmp_list\" \"$tmp_tar\"' EXIT && "+
			"if tar --help 2>&1 | grep -q -- '--null'; then "+
			"find . \\( -name .git -prune \\) -o \\( -name node_modules -type d -prune -print0 \\) > \"$tmp_list\" && "+
			"[ -s \"$tmp_list\" ] && "+
			"GZIP=-1 tar -czf \"$tmp_tar\" --null -T \"$tmp_list\"; "+
			"else "+
			"find . \\( -name .git -prune \\) -o \\( -name node_modules -type d -prune -print \\) > \"$tmp_list\" && "+
			"[ -s \"$tmp_list\" ] && "+
			"GZIP=-1 tar -czf \"$tmp_tar\" -T \"$tmp_list\"; "+
			"fi && "+
			"curl -fsSL -X PUT -H 'Expect:' -T \"$tmp_tar\" %s && wc -c < \"$tmp_tar\"",
		quotePOSIXArg(repoDir),
		quotePOSIXArg(putURL),
	)
}

func (s *Server) restoreOrBootstrapNodeDeps(ctx context.Context, sbxKey string, target gitTarget, localRepoDir string, opts depsCacheOptions) depsCacheResult {
	spec := detectNodeDepsSpec(localRepoDir, target.Owner, target.Repo, opts.Tag)
	if spec == nil {
		return depsCacheResult{Status: "skipped"}
	}
	cs := s.cacheObjectStore()
	if cs == nil || s.Sandbox == nil {
		return depsCacheResult{Status: "skipped"}
	}

	start := time.Now()
	if !opts.Fresh {
		headCtx, headCancel := context.WithTimeout(ctx, 15*time.Second)
		exists, herr := cs.Head(headCtx, spec.CacheKey)
		headCancel()
		if herr != nil {
			log.Printf("[deps-cache] head error key=%s: %v", spec.CacheKey, herr)
		} else if exists {
			getURL, perr := cs.PresignURL(http.MethodGet, spec.CacheKey, depsCachePresignGetTTL)
			if perr != nil {
				log.Printf("[deps-cache] presign GET error key=%s: %v", spec.CacheKey, perr)
			} else {
				restoreCmd := buildWarmRestoreCommand(target.Repo, spec, getURL)
				res, eerr := s.Sandbox.Exec(ctx, sbxKey, "", restoreCmd, depsCacheRestoreCap)
				if eerr == nil && res.ExitCode == 0 {
					dur := time.Since(start)
					log.Printf("[deps-cache] hit key=%s repo=%s/%s pm=%s dur=%dms", spec.CacheKey, target.Owner, target.Repo, spec.PackageManager, dur.Milliseconds())
					return depsCacheResult{
						Status:         "hit",
						Key:            spec.CacheKey,
						PackageManager: spec.PackageManager,
						Duration:       dur,
					}
				}
				errDetail := ""
				if eerr != nil {
					errDetail = eerr.Error()
				} else {
					errDetail = fmt.Sprintf("exit=%d stderr=%s", res.ExitCode, strings.TrimSpace(res.Stderr))
				}
				log.Printf("[deps-cache] warm restore failed key=%s (%s), falling back to cold install", spec.CacheKey, truncateHeadTail(errDetail, 200, 300))
			}
		}
	}

	installCmd := buildColdInstallCommand(target.Repo, spec)
	if installCmd == "" {
		return depsCacheResult{Status: "skipped"}
	}
	installCtx, installCancel := context.WithTimeout(ctx, depsCacheInstallCap+10*time.Second)
	res, ierr := s.Sandbox.Exec(installCtx, sbxKey, "", installCmd, depsCacheInstallCap)
	installCancel()
	dur := time.Since(start)
	if ierr != nil || res.ExitCode != 0 {
		warn := ""
		if ierr != nil {
			warn = ierr.Error()
		} else {
			warn = fmt.Sprintf("%s install exit %d: %s", spec.PackageManager, res.ExitCode, truncateHeadTail(strings.TrimSpace(res.Stderr+"\n"+res.Stdout), 200, 400))
		}
		log.Printf("[deps-cache] cold install warning key=%s repo=%s/%s dur=%dms: %s", spec.CacheKey, target.Owner, target.Repo, dur.Milliseconds(), warn)
		return depsCacheResult{
			Status:         "miss_failed",
			Key:            spec.CacheKey,
			PackageManager: spec.PackageManager,
			Warning:        warn,
			Duration:       dur,
		}
	}

	log.Printf("[deps-cache] miss installed key=%s repo=%s/%s pm=%s dur=%dms", spec.CacheKey, target.Owner, target.Repo, spec.PackageManager, dur.Milliseconds())

	if putURL, perr := cs.PresignURL(http.MethodPut, spec.CacheKey, depsCachePresignPutTTL); perr != nil {
		log.Printf("[deps-cache] presign PUT error key=%s: %v", spec.CacheKey, perr)
	} else {
		s.uploadNodeDepsCacheAsync(sbxKey, target.Repo, spec.CacheKey, putURL)
	}

	return depsCacheResult{
		Status:         "miss",
		Key:            spec.CacheKey,
		PackageManager: spec.PackageManager,
		Duration:       dur,
	}
}

func (s *Server) uploadNodeDepsCacheAsync(sbxKey, repo, cacheKey, putURL string) {
	s.depsCacheUploadMu.Lock()
	if s.depsCacheUploading == nil {
		s.depsCacheUploading = make(map[string]bool)
	}
	if s.depsCacheUploading[cacheKey] {
		s.depsCacheUploadMu.Unlock()
		return
	}
	s.depsCacheUploading[cacheKey] = true
	s.depsCacheUploadMu.Unlock()

	go func() {
		defer func() {
			s.depsCacheUploadMu.Lock()
			delete(s.depsCacheUploading, cacheKey)
			s.depsCacheUploadMu.Unlock()
		}()
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), depsCacheUploadCap+15*time.Second)
		defer cancel()
		cmd := buildPackAndUploadCommand(repo, putURL)
		res, err := s.Sandbox.Exec(ctx, sbxKey, "", cmd, depsCacheUploadCap)
		dur := time.Since(start)
		if err != nil {
			log.Printf("[deps-cache] upload error key=%s dur=%dms: %v", cacheKey, dur.Milliseconds(), err)
			return
		}
		if res.ExitCode != 0 {
			log.Printf("[deps-cache] upload failed key=%s exit=%d dur=%dms stderr=%s", cacheKey, res.ExitCode, dur.Milliseconds(), truncateHeadTail(strings.TrimSpace(res.Stderr), 200, 300))
			return
		}
		sizeBytes := strings.TrimSpace(res.Stdout)
		log.Printf("[deps-cache] uploaded key=%s bytes=%s dur=%dms", cacheKey, sizeBytes, dur.Milliseconds())
	}()
}

func formatDepsCacheSuffix(res depsCacheResult) string {
	switch res.Status {
	case "hit":
		return fmt.Sprintf("; deps cache hit (%s, %s in %s)", res.PackageManager, res.Key, res.Duration.Round(100*time.Millisecond))
	case "miss":
		return fmt.Sprintf("; deps cache miss (installed via %s in %s, uploading %s asynchronously)", res.PackageManager, res.Duration.Round(100*time.Millisecond), res.Key)
	case "miss_failed":
		return fmt.Sprintf("; deps cache warning: %s", res.Warning)
	default:
		return ""
	}
}

func detectGoVersion(repoDir string) string {
	raw, err := os.ReadFile(filepath.Join(repoDir, "go.mod"))
	if err != nil {
		return ""
	}
	var goVer, toolchainVer string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		if fields[0] == "toolchain" && strings.HasPrefix(fields[1], "go") {
			toolchainVer = strings.TrimPrefix(fields[1], "go")
		} else if fields[0] == "go" && goVer == "" {
			goVer = fields[1]
		}
	}
	ver := toolchainVer
	if ver == "" {
		ver = goVer
	}
	if ver == "" {
		return sandboxDefaultGoVer
	}
	for _, r := range ver {
		if !((r >= '0' && r <= '9') || r == '.') {
			return sandboxDefaultGoVer
		}
	}
	parts := strings.Split(ver, ".")
	if len(parts) == 2 {
		ver += ".0"
	}
	return ver
}

func buildEnsureGoCommand(ver string) string {
	if strings.TrimSpace(ver) == "" {
		ver = sandboxDefaultGoVer
	}
	tarURL := fmt.Sprintf("https://go.dev/dl/go%s.linux-amd64.tar.gz", ver)
	fallbackURL := fmt.Sprintf("https://go.dev/dl/go%s.linux-amd64.tar.gz", sandboxDefaultGoVer)
	return fmt.Sprintf(
		"%s; if command -v go >/dev/null 2>&1; then exit 0; fi; "+
			"mkdir -p /var/tmp && tmp_tgz=\"/var/tmp/go-install-$$.tar.gz\" && trap 'rm -f \"$tmp_tgz\"' EXIT && "+
			"(curl -fsSL %s -o \"$tmp_tgz\" || curl -fsSL %s -o \"$tmp_tgz\") && "+
			"rm -rf /usr/local/go && tar -C /usr/local -xzf \"$tmp_tgz\" && "+
			"ln -sf /usr/local/go/bin/go /usr/local/bin/go && ln -sf /usr/local/go/bin/gofmt /usr/local/bin/gofmt && "+
			"go version",
		sandboxNPMPathExport,
		quotePOSIXArg(tarURL),
		quotePOSIXArg(fallbackURL),
	)
}

func (s *Server) ensureGoToolchainInSandbox(ctx context.Context, sbxKey, localRepoDir string) string {
	if s.Sandbox == nil {
		return ""
	}
	ver := detectGoVersion(localRepoDir)
	if ver == "" {
		return ""
	}
	start := time.Now()
	installCtx, cancel := context.WithTimeout(ctx, sandboxGoInstallCap+10*time.Second)
	defer cancel()
	res, err := s.Sandbox.Exec(installCtx, sbxKey, "", buildEnsureGoCommand(ver), sandboxGoInstallCap)
	dur := time.Since(start)
	if err != nil {
		log.Printf("[go-bootstrap] warning key=%s ver=%s dur=%dms: %v", sbxKey, ver, dur.Milliseconds(), err)
		return fmt.Sprintf("; go bootstrap warning: %v", err)
	}
	if res.ExitCode != 0 {
		msg := truncateHeadTail(strings.TrimSpace(res.Stderr+"\n"+res.Stdout), 120, 200)
		log.Printf("[go-bootstrap] warning key=%s ver=%s exit=%d dur=%dms: %s", sbxKey, ver, res.ExitCode, dur.Milliseconds(), msg)
		return fmt.Sprintf("; go bootstrap warning: exit %d: %s", res.ExitCode, msg)
	}
	out := strings.TrimSpace(res.Stdout)
	if out == "" {
		return ""
	}
	log.Printf("[go-bootstrap] installed key=%s ver=%s dur=%dms (%s)", sbxKey, ver, dur.Milliseconds(), out)
	return fmt.Sprintf("; %s installed in %s", out, dur.Round(100*time.Millisecond))
}

func buildEnsureBaseToolsCommand() string {
	return fmt.Sprintf(
		"%s; need_apt=\"\"; "+
			"command -v jq >/dev/null 2>&1 || need_apt=\"$need_apt jq\"; "+
			"command -v make >/dev/null 2>&1 || need_apt=\"$need_apt make\"; "+
			"need_bun=0; command -v bun >/dev/null 2>&1 || need_bun=1; "+
			"if [ -z \"$need_apt\" ] && [ \"$need_bun\" -eq 0 ]; then exit 0; fi; "+
			"installed=\"\"; "+
			"if [ -n \"$need_apt\" ] && command -v apt-get >/dev/null 2>&1; then "+
			"DEBIAN_FRONTEND=noninteractive apt-get update -qq >/dev/null 2>&1 && "+
			"DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $need_apt >/dev/null 2>&1 && "+
			"rm -rf /var/lib/apt/lists/* && installed=\"$installed$need_apt\"; fi; "+
			"if [ \"$need_bun\" -eq 1 ]; then "+
			"PM_PREFIX=%s; mkdir -p \"$PM_PREFIX/bin\" /var/tmp; "+
			"if TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=512 npm i -g --prefix \"$PM_PREFIX\" --cache /var/tmp/flockr-npm-pm-cache --no-audit --no-fund bun >/dev/null 2>&1; then "+
			"if [ -x \"$PM_PREFIX/bin/bun\" ] && [ -w /usr/local/bin ]; then ln -sf \"$PM_PREFIX/bin/bun\" /usr/local/bin/bun; fi; "+
			"installed=\"$installed bun\"; fi; "+
			"rm -rf /var/tmp/flockr-npm-pm-cache; fi; "+
			"echo \"$installed\" | xargs",
		sandboxNPMPathExport,
		quotePOSIXArg(sandboxNPMGlobalPrefix),
	)
}

func (s *Server) ensureBaseToolsInSandbox(ctx context.Context, sbxKey string) string {
	if s.Sandbox == nil {
		return ""
	}
	start := time.Now()
	installCtx, cancel := context.WithTimeout(ctx, sandboxBaseToolsCap+10*time.Second)
	defer cancel()
	res, err := s.Sandbox.Exec(installCtx, sbxKey, "", buildEnsureBaseToolsCommand(), sandboxBaseToolsCap)
	dur := time.Since(start)
	if err != nil {
		log.Printf("[tools-bootstrap] warning key=%s dur=%dms: %v", sbxKey, dur.Milliseconds(), err)
		return fmt.Sprintf("; tools bootstrap warning: %v", err)
	}
	if res.ExitCode != 0 {
		msg := truncateHeadTail(strings.TrimSpace(res.Stderr+"\n"+res.Stdout), 120, 200)
		log.Printf("[tools-bootstrap] warning key=%s exit=%d dur=%dms: %s", sbxKey, res.ExitCode, dur.Milliseconds(), msg)
		return fmt.Sprintf("; tools bootstrap warning: exit %d: %s", res.ExitCode, msg)
	}
	out := strings.TrimSpace(res.Stdout)
	if out == "" {
		return ""
	}
	log.Printf("[tools-bootstrap] installed key=%s tools=%q dur=%dms", sbxKey, out, dur.Milliseconds())
	return fmt.Sprintf("; tools [%s] installed in %s", out, dur.Round(100*time.Millisecond))
}

func (s *Server) preserveNodeModules(ctx context.Context, sbxKey, repo string) string {
	if s.Sandbox == nil || strings.TrimSpace(repo) == "" {
		return ""
	}
	stashID := fmt.Sprintf("%s-%d", sanitizeCacheSegment(repo), time.Now().UnixNano())
	repoDir := "/workspace/" + repo
	stashDir := "/var/tmp/.flockr-nm-stash/" + stashID
	cmd := fmt.Sprintf(
		"repo=%s; stash=%s; [ -d \"$repo\" ] || exit 0; rm -rf \"$stash\"; "+
			"cd \"$repo\" && find . \\( -name .git -prune \\) -o \\( -name node_modules -type d -prune -print \\) | while IFS= read -r rel; do "+
			"rel=\"${rel#./}\"; [ -n \"$rel\" ] || continue; "+
			"parent=\"$(dirname \"$rel\")\"; mkdir -p \"$stash/$parent\" && mv \"$repo/$rel\" \"$stash/$rel\"; "+
			"done; [ -d \"$stash\" ] && echo stashed || true",
		quotePOSIXArg(repoDir),
		quotePOSIXArg(stashDir),
	)
	res, err := s.Sandbox.Exec(ctx, sbxKey, "", cmd, 45*time.Second)
	if err != nil {
		log.Printf("[deps-cache] preserve node_modules warning repo=%s: %v", repo, err)
		return ""
	}
	if strings.Contains(res.Stdout, "stashed") {
		return stashID
	}
	return ""
}

func (s *Server) restoreNodeModules(ctx context.Context, sbxKey, repo, stashID string) {
	if stashID == "" || s.Sandbox == nil || strings.TrimSpace(repo) == "" {
		return
	}
	restoreCtx := ctx
	var cancel context.CancelFunc
	if restoreCtx == nil || restoreCtx.Err() != nil {
		restoreCtx, cancel = context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
	}
	repoDir := "/workspace/" + repo
	stashDir := "/var/tmp/.flockr-nm-stash/" + stashID
	cmd := fmt.Sprintf(
		"repo=%s; stash=%s; [ -d \"$stash\" ] || exit 0; "+
			"if [ -d \"$repo\" ]; then "+
			"cd \"$stash\" && find . -name node_modules -type d -prune -print | while IFS= read -r rel; do "+
			"rel=\"${rel#./}\"; [ -n \"$rel\" ] || continue; "+
			"parent=\"$(dirname \"$rel\")\"; "+
			"if [ \"$parent\" = \".\" ] || [ -d \"$repo/$parent\" ]; then rm -rf \"$repo/$rel\" && mv \"$stash/$rel\" \"$repo/$rel\"; fi; "+
			"done; fi; rm -rf \"$stash\"",
		quotePOSIXArg(repoDir),
		quotePOSIXArg(stashDir),
	)
	if _, err := s.Sandbox.Exec(restoreCtx, sbxKey, "", cmd, 45*time.Second); err != nil {
		log.Printf("[deps-cache] restore node_modules warning repo=%s stash=%s: %v", repo, stashID, err)
	}
}

func (s *Server) handleClearSandboxDepsCache(w http.ResponseWriter, r *http.Request) {
	cs := s.cacheObjectStore()
	if cs == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "sandbox cache store is not configured"})
		return
	}
	var in struct {
		Key      string `json:"key"`
		Ref      string `json:"ref"`
		Owner    string `json:"owner"`
		Repo     string `json:"repo"`
		Branch   string `json:"branch"`
		CacheTag string `json:"cache_tag"`
		Rebuild  bool   `json:"rebuild"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	key := strings.TrimSpace(in.Key)
	if key != "" {
		if !strings.HasPrefix(key, depsCacheKeyPrefix) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key must start with " + depsCacheKeyPrefix})
			return
		}
		existed, _ := cs.Head(r.Context(), key)
		if err := cs.Delete(r.Context(), key); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "cleared",
			"key":     key,
			"existed": existed,
		})
		return
	}

	target, refBranch, err := s.resolveTargetFromToolArgs(r.Context(), in.Ref, in.Owner, in.Repo, "")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		branch = refBranch
	}

	tmpDir, err := os.MkdirTemp("", "flockr-cache-clear-*")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	defer os.RemoveAll(tmpDir)
	localRepoDir := filepath.Join(tmpDir, target.Repo)
	transportURL := s.hostTransportURL(target)

	cloneArgs := []string{"clone", "--depth", "1"}
	if branch != "" {
		cloneArgs = append(cloneArgs, "--branch", branch)
	}
	cloneArgs = append(cloneArgs, transportURL, localRepoDir)
	if out, stderr, gerr := runHostGit(r.Context(), "", cloneArgs...); gerr != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("host git clone failed: %w (%s)", gerr, strings.TrimSpace(stderr+out)))
		return
	}

	spec := detectNodeDepsSpec(localRepoDir, target.Owner, target.Repo, in.CacheTag)
	if spec == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "skipped",
			"reason": "no node lockfile detected",
		})
		return
	}

	existed, _ := cs.Head(r.Context(), spec.CacheKey)
	if err := cs.Delete(r.Context(), spec.CacheKey); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	resp := map[string]any{
		"status":          "cleared",
		"key":             spec.CacheKey,
		"package_manager": spec.PackageManager,
		"existed":         existed,
	}
	if in.Rebuild && s.Sandbox != nil {
		ref := fmt.Sprintf("%s:%s/%s", target.Provider, target.Owner, target.Repo)
		sbxKey := sandboxKeyForAgent(sqlcgen.ActorsAgent{
			ID:      target.Owner + "-" + target.Repo,
			RepoRef: ref,
		})
		s.invalidateSandboxReady(sbxKey)
		msg, cerr := s.cloneRepoIntoSandboxWithOpts(r.Context(), sbxKey, ref, target.Owner, target.Repo, branch, depsCacheOptions{
			Fresh: true,
			Tag:   in.CacheTag,
		})
		if cerr != nil {
			writeErr(w, http.StatusInternalServerError, cerr)
			return
		}
		resp["status"] = "rebuilt"
		resp["message"] = msg
	}
	writeJSON(w, http.StatusOK, resp)
}
