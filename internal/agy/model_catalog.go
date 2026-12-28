package agy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/longafterx/cpa-agy-relay/internal/cliinstall"
	"github.com/longafterx/cpa-agy-relay/internal/process"
)

const (
	catalogTTL         = time.Minute
	acpDiscoverTimeout = 20 * time.Second
)

var catalogRetryAfter = 10 * time.Second

type catalogEntry struct {
	home       string
	fetchedAt  time.Time
	failedAt   time.Time
	models     []Model
	nativeByID map[string]string
	loading    *catalogLoad
}

// A cold registration may wait for capacity. A request-time model lookup
// must leave that wait to execution. Publish the outcome to all waiters so
// a blocked account does not spend the timeout once per concurrent caller.
type catalogLoad struct {
	done       chan struct{}
	admission  acpAdmission
	models     []Model
	nativeByID map[string]string
	err        error
}

type catalogState struct {
	sync.Mutex
	entries map[string]*catalogEntry
}

var modelCatalog = catalogState{entries: map[string]*catalogEntry{}}

func catalogKey(cfg Config) string {
	return strings.Join([]string{cfg.BinaryPath, "acp", cfg.AccountHome}, "\x00")
}

// modelCatalogDiskCache is the last discovery that succeeded. `agy models` fails
// while an account is rate limited, when the CLI times out, or on a transient
// network error, and publishing a catalog without the discovered models makes
// every agy/* request fail with an unknown model, so a failed refresh falls back
// to the previous catalog and to this cache.
type modelCatalogDiskCache struct {
	BinaryPath  string            `json:"binary_path"`
	AccountHome string            `json:"account_home,omitempty"`
	Models      []Model           `json:"models"`
	NativeByID  map[string]string `json:"native_by_id"`
}

// modelCacheDirOverride lets tests point the cache at a temporary directory; the
// platform cache root differs per OS, so redirecting $HOME/XDG_CACHE_HOME is not
// portable.
var modelCacheDirOverride string

// modelCatalogCachePath returns the cached catalog path. It reports false when no
// per-user cache directory exists: falling back to os.TempDir() would put a
// predictable path in a shared directory where another local user could pre-create
// a symlink or FIFO for the plugin to follow or block on.
func modelCatalogCachePath() (string, bool) {
	if modelCacheDirOverride != "" {
		return filepath.Join(modelCacheDirOverride, PluginID, "models.json"), true
	}
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return "", false
	}
	return filepath.Join(dir, PluginID, "models.json"), true
}

func modelCatalogCachePathFor(cfg Config) (string, bool) {
	base, ok := modelCatalogCachePath()
	if cfg.DataDir != "" && modelCacheDirOverride == "" {
		base, ok = filepath.Join(cfg.DataDir, "cache", "models.json"), true
	}
	if !ok {
		return "", false
	}
	if cfg.AccountHome == "" {
		return base, true
	}
	sum := sha256.Sum256([]byte(cfg.AccountHome))
	return filepath.Join(filepath.Dir(base), "accounts", hex.EncodeToString(sum[:6])+".json"), true
}

// writeModelCatalogCache persists a discovery. Only call it after `agy models`
// exited successfully; a partial catalog would otherwise outlive the failure.
func writeModelCatalogCache(cfg Config, models []Model, nativeByID map[string]string) {
	path, ok := modelCatalogCachePathFor(cfg)
	if !ok {
		return
	}
	payload, err := json.Marshal(modelCatalogDiskCache{
		BinaryPath:  cfg.BinaryPath,
		AccountHome: cfg.AccountHome,
		Models:      models,
		NativeByID:  nativeByID,
	})
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if cfg.DataDir != "" && modelCacheDirOverride == "" {
		cache, err := cliinstall.EnsureDir(cfg.DataDir, "cache")
		if err != nil {
			return
		}
		if cfg.AccountHome != "" {
			if _, err := cliinstall.EnsureDir(cache, "accounts"); err != nil {
				return
			}
		}
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	// Write beside the target and rename: a partial write must not destroy the
	// last valid catalog.
	tmp, err := os.CreateTemp(dir, "models-*.json")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
	}
}

func readModelCatalogCache(cfg Config) ([]Model, map[string]string) {
	path, ok := modelCatalogCachePathFor(cfg)
	if !ok {
		return nil, nil
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	var cached modelCatalogDiskCache
	if err := json.Unmarshal(payload, &cached); err != nil {
		return nil, nil
	}
	if cached.BinaryPath != cfg.BinaryPath || cached.AccountHome != cfg.AccountHome || len(cached.Models) == 0 {
		return nil, nil
	}
	return cached.Models, cached.NativeByID
}

// mergeCatalogModels keeps the first entry per ID so a stale cache cannot shadow
// a freshly discovered model.
func mergeCatalogModels(primary, extra []Model) []Model {
	seen := make(map[string]struct{}, len(primary))
	merged := make([]Model, 0, len(primary)+len(extra))
	for _, group := range [][]Model{primary, extra} {
		for _, model := range group {
			if _, ok := seen[model.ID]; ok {
				continue
			}
			seen[model.ID] = struct{}{}
			merged = append(merged, model)
		}
	}
	return merged
}

func mergeCatalogMapping(primary, extra map[string]string) map[string]string {
	merged := make(map[string]string, len(primary)+len(extra))
	for key, value := range extra {
		merged[key] = value
	}
	for key, value := range primary {
		merged[key] = value
	}
	return merged
}

func invalidateModels() {
	modelCatalog.Lock()
	modelCatalog.entries = map[string]*catalogEntry{}
	modelCatalog.Unlock()
}

func catalogConfigs(cfg Config) []Config {
	if cfg.AccountHome != "" {
		return []Config{cfg}
	}
	homes, _ := enabledAgyHomes(AuthDir())
	if len(homes) == 0 {
		return []Config{cfg}
	}
	configs := make([]Config, 0, len(homes))
	for _, home := range homes {
		accountCfg := cfg
		accountCfg.AccountHome = home
		configs = append(configs, accountCfg)
	}
	return configs
}

func CachedModels(cfg Config) []Model {
	configs := catalogConfigs(cfg)
	var merged []Model
	seen := map[string]bool{}
	modelCatalog.Lock()
	for _, accountCfg := range configs {
		if entry := modelCatalog.entries[catalogKey(accountCfg)]; entry != nil {
			for _, m := range entry.models {
				if !seen[m.ID] {
					seen[m.ID] = true
					merged = append(merged, m)
				}
			}
		}
	}
	modelCatalog.Unlock()
	if len(merged) == 0 {
		merged, _ = builtinCatalog()
	}
	return cloneModels(merged)
}

func ReconcileAccounts() {
	homes, ok := enabledAgyHomes(AuthDir())
	if !ok {
		return
	}
	enabled := make(map[string]bool, len(homes))
	for _, home := range homes {
		enabled[home] = true
	}
	modelCatalog.Lock()
	for key, entry := range modelCatalog.entries {
		if !enabled[entry.home] {
			delete(modelCatalog.entries, key)
		}
	}
	modelCatalog.Unlock()
	retireACPExcept(enabled)
}

func standardBuiltinModels() []Model {
	return []Model{
		{
			ID:                         ProviderID + "/default",
			Object:                     "model",
			OwnedBy:                    "google-antigravity-cli",
			DisplayName:                "Antigravity CLI (default model)",
			Name:                       ProviderID + "/default",
			Description:                "Uses the default model selected by the installed official agy CLI.",
			SupportedGenerationMethods: []string{"chat"},
			UserDefined:                true,
		},
	}
}

func discoverModels(cfg Config) []Model {
	models, _, _ := loadCatalog(cfg, waitForACPSlot)
	return cloneModels(models)
}

func builtinCatalog() ([]Model, map[string]string) {
	models := standardBuiltinModels()
	return models, map[string]string{models[0].ID: ""}
}

// loadCatalog coalesces first loads by account. Only upstream failures
// trigger the retry backoff. An acp_busy miss can be retried as soon as a
// different HOME releases its resident.
func loadCatalog(cfg Config, admission acpAdmission) (models []Model, nativeByID map[string]string, err error) {
	key := catalogKey(cfg)
	for {
		modelCatalog.Lock()
		if err := cfg.ValidateProxy(); err != nil {
			modelCatalog.Unlock()
			return nil, nil, err
		}
		entry := modelCatalog.entries[key]
		if entry == nil {
			entry = &catalogEntry{home: cfg.AccountHome}
			modelCatalog.entries[key] = entry
		}
		cached := len(entry.models) > 0
		backingOff := time.Since(entry.failedAt) < catalogRetryAfter
		switch {
		case cached && (time.Since(entry.fetchedAt) < catalogTTL || entry.loading != nil || backingOff):
			models, nativeByID = entry.models, entry.nativeByID
			modelCatalog.Unlock()
			return models, nativeByID, nil
		case entry.loading != nil:
			load := entry.loading
			modelCatalog.Unlock()
			if admission == skipBusyACP && load.admission == waitForACPSlot {
				// The registration may be queued behind another HOME.
				// Resolve from disk or let the request use its model ID.
				if models, nativeByID = readModelCatalogCache(cfg); len(models) > 0 {
					return normalizeCachedModelNames(models), nativeByID, nil
				}
				models, nativeByID = builtinCatalog()
				return models, nativeByID, errACPBusy
			}
			<-load.done
			if load.err == errACPBusy && load.admission == skipBusyACP && admission == waitForACPSlot {
				// A registration joining an opportunistic lookup still
				// has its full slot wait available.
				continue
			}
			return load.models, load.nativeByID, load.err
		case backingOff:
			modelCatalog.Unlock()
			if models, nativeByID = readModelCatalogCache(cfg); len(models) > 0 {
				return normalizeCachedModelNames(models), nativeByID, nil
			}
			models, nativeByID = builtinCatalog()
			return models, nativeByID, modelDiscoveryError()
		}
		load := &catalogLoad{done: make(chan struct{}), admission: admission}
		entry.loading = load
		fallback, mapping := entry.models, entry.nativeByID
		modelCatalog.Unlock()

		if !cached {
			fallback, mapping = readModelCatalogCache(cfg)
		}
		mode := admission
		if len(fallback) > 0 {
			mode = skipBusyACP
		}
		models, nativeByID, err = discoverCatalog(cfg, mode)
		now := time.Now()
		modelCatalog.Lock()
		entry.loading = nil
		if err == nil {
			entry.fetchedAt, entry.failedAt = now, time.Time{}
		} else {
			if isModelDiscoveryError(err) {
				entry.failedAt = now
			}
			if len(fallback) > 0 {
				if cached {
					models, nativeByID = fallback, mapping
				} else {
					models = mergeCatalogModels(models, normalizeCachedModelNames(fallback))
					nativeByID = mergeCatalogMapping(nativeByID, mapping)
				}
				err = nil
			}
		}
		if err == nil && modelCatalog.entries[key] == entry {
			entry.models, entry.nativeByID = models, nativeByID
		}
		load.models, load.nativeByID, load.err = models, nativeByID, err
		close(load.done)
		modelCatalog.Unlock()
		return models, nativeByID, err
	}
}

func discoverCatalog(cfg Config, admission acpAdmission) ([]Model, map[string]string, error) {
	models, nativeByID := builtinCatalog()
	discoveryComplete := false

	if discovered, mapping, err := discoverModelsACP(cfg, admission); err == nil {
		models = append(models, discovered...)
		mergeDiscoveredNativeMap(nativeByID, mapping)
		discoveryComplete = true
	} else if code := AsError(err).Code; code == CodeRequestScoped || code == "plugin_quiescing" || code == "agy_acp_invalidated" {
		// Do not launch a second CLI to work around a local capacity or
		// lifecycle decision. loadCatalog can still use the last good cache.
		return models, nativeByID, err
	}

	if err := ValidateBinaryPath(cfg.BinaryPath); err == nil && !discoveryComplete {
		ctx, cancel := context.WithTimeout(cfg.RouteContext(), 15*time.Second)
		defer cancel()
		binPath := cfg.CLIPath()
		cmd := exec.CommandContext(ctx, binPath, "models")
		process.ConfigureGroup(cmd)
		if err := cfg.ApplyCommandEnv(cmd); err != nil {
			return models, nativeByID, err
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if cfg.Workdir != "" {
			cmd.Dir = cfg.Workdir
		}

		if err := cmd.Start(); err == nil {
			process.Children.Add(cmd)
			waitErr := cmd.Wait()
			process.Children.Remove(cmd)
			discovered, mapping := parseAgyModelLines(stdout.String())
			// Only a clean exit means the listing is complete.
			if waitErr == nil && len(discovered) > 0 {
				models = append(models, discovered...)
				mergeDiscoveredNativeMap(nativeByID, mapping)
				discoveryComplete = true
			}
		}
	}

	// CLIProxyAPI lists Gemini-format models as models/<Name>; keep the routable ID there and
	// the label in DisplayName, so clients that fetch the Gemini list get usable model IDs.
	for i := range models {
		models[i].Name = models[i].ID
	}
	if !discoveryComplete {
		return models, nativeByID, modelDiscoveryError()
	}
	writeModelCatalogCache(cfg, models, nativeByID)
	return models, nativeByID, nil
}

// discoverModelsACP lists the models of cfg's account from its resident agy.
func discoverModelsACP(cfg Config, admission acpAdmission) ([]Model, map[string]string, error) {
	if err := beginACPWork(); err != nil {
		return nil, nil, err
	}
	defer endACPWork()

	ctx, cancel := context.WithTimeout(context.Background(), acpDiscoverTimeout)
	defer cancel()
	c, err := acquireResident(ctx, cfg, admission)
	if err != nil {
		return nil, nil, err
	}
	defer releaseACP(c)
	cwd := resolveSessionWorkdir(cfg.Workdir)
	set, err := c.listModels(ctx, cwd)
	if err != nil {
		retireColdACP(c)
		return nil, nil, err
	}
	var models []Model
	mapping := map[string]string{}
	seen := map[string]bool{}
	add := func(o acpModelOption, description string) {
		id := ProviderID + "/" + o.ID
		if seen[id] {
			return
		}
		seen[id] = true
		label := nonEmpty(o.Name, humanizeModelName(o.ID))
		models = append(models, Model{
			ID:                         id,
			Object:                     "model",
			OwnedBy:                    "google-antigravity-cli",
			DisplayName:                label,
			Name:                       id,
			Description:                description,
			SupportedGenerationMethods: []string{"chat"},
			UserDefined:                true,
		})
		mapping[id] = o.ID
		mapping[label] = o.ID
	}
	for _, o := range set.Bases {
		add(o, "Discovered from the resident agy acp session with configurable reasoning effort.")
	}
	for _, o := range set.Variants {
		add(o, "Discovered from the resident agy acp session.")
	}
	if len(models) == 0 {
		return nil, nil, fmt.Errorf("agy acp reported no models")
	}
	return models, mapping, nil
}

// mergeDiscoveredNativeMap records direct and base-slug mappings deterministically.
func mergeDiscoveredNativeMap(nativeByID, mapping map[string]string) {
	// Pass 1: record direct mappings. Pass 2: normalize derived base slugs so
	// map iteration order never lets a display label overwrite a clean base slug.
	for id, native := range mapping {
		nativeByID[id] = native
		slug := strings.TrimPrefix(id, ProviderID+"/")
		nativeByID[slug] = native
		nativeByID["antigravity/"+slug] = native
	}
	for id := range mapping {
		slug := strings.TrimPrefix(id, ProviderID+"/")
		baseSlug := stripEffortSuffix(slug)
		if baseSlug != slug {
			nativeByID[baseSlug] = baseSlug
			nativeByID[ProviderID+"/"+baseSlug] = baseSlug
			nativeByID["antigravity/"+baseSlug] = baseSlug
		}
	}
}

func normalizeCachedModelNames(models []Model) []Model {
	out := cloneModels(models)
	for i := range out {
		if out[i].ID != "" {
			out[i].Name = out[i].ID
		}
	}
	return out
}

func cloneModels(in []Model) []Model {
	out := make([]Model, len(in))
	copy(out, in)
	for i := range out {
		out[i].SupportedGenerationMethods = append([]string(nil), out[i].SupportedGenerationMethods...)
	}
	return out
}

func parseAgyModelLines(output string) ([]Model, map[string]string) {
	byID := map[string]Model{}
	nativeByID := map[string]string{}

	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		line = strings.TrimSpace(strings.TrimLeft(line, "*•-"))
		if line == "" {
			continue
		}

		native := ""
		label := ""
		slug := ""
		if parts := strings.SplitN(line, "\t", 2); len(parts) == 2 {
			slug = strings.TrimSpace(parts[0])
			label = strings.TrimSpace(parts[1])
			native = slug
		} else {
			fields := strings.Fields(line)
			if len(fields) >= 2 && looksLikeModelSlug(fields[0]) {
				slug = fields[0]
				label = strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
				native = slug
			} else if len(fields) == 1 && looksLikeModelSlug(fields[0]) {
				slug = fields[0]
				label = humanizeModelName(slug)
				native = slug
			} else {
				label = line
				slug = slugifyModelLabel(label)
				native = label
			}
		}
		if slug == "" || label == "" {
			continue
		}

		name := label
		if name == "" || name == slug || looksLikeModelSlug(name) {
			name = humanizeModelName(slug)
		}

		id := ProviderID + "/" + slug
		if _, exists := byID[id]; !exists {
			byID[id] = Model{
				ID:                         id,
				Object:                     "model",
				OwnedBy:                    "google-antigravity-cli",
				DisplayName:                name,
				Name:                       id,
				Description:                "Discovered from the installed official agy CLI.",
				SupportedGenerationMethods: []string{"chat"},
				UserDefined:                true,
			}
			nativeByID[id] = native
			nativeByID[name] = native
		}

		baseSlug := stripEffortSuffix(slug)
		if baseSlug != slug {
			baseID := ProviderID + "/" + baseSlug
			baseName := stripEffortLabel(name)
			if baseName == "" || baseName == baseSlug || looksLikeModelSlug(baseName) {
				baseName = humanizeModelName(baseSlug)
			}
			if _, exists := byID[baseID]; !exists {
				byID[baseID] = Model{
					ID:                         baseID,
					Object:                     "model",
					OwnedBy:                    "google-antigravity-cli",
					DisplayName:                baseName,
					Name:                       baseID,
					Description:                "Discovered from the installed official agy CLI with configurable reasoning effort.",
					SupportedGenerationMethods: []string{"chat"},
					UserDefined:                true,
				}
			}
			nativeByID[baseID] = baseSlug
			nativeByID[baseName] = baseSlug
		}
	}

	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	models := make([]Model, 0, len(ids))
	for _, id := range ids {
		models = append(models, byID[id])
	}
	return models, nativeByID
}

func looksLikeModelSlug(s string) bool {
	if !strings.Contains(s, "-") || strings.ContainsAny(s, "()[]{}") {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func slugifyModelLabel(label string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(label) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func resolveNativeModel(model string, cfg Config) string {
	cleanModel := strings.TrimSpace(model)
	cleanModel = strings.TrimPrefix(cleanModel, "antigravity/")
	cleanModel = strings.TrimPrefix(cleanModel, ProviderID+"/")

	if cleanModel == "" || cleanModel == "default" {
		return ""
	}

	_, nativeByID, _ := loadCatalog(cfg, skipBusyACP)

	if native, ok := nativeByID[cleanModel]; ok && native != "" {
		return native
	}
	if native, ok := nativeByID[ProviderID+"/"+cleanModel]; ok && native != "" {
		return native
	}
	return cleanModel
}

// ModelsForAccount returns a snapshot of the selected account's catalog.
func ModelsForAccount(metadata map[string]any) ([]Model, error) {
	cfg, err := WithAccount(CurrentConfig(), metadata)
	if err != nil {
		return nil, err
	}
	models, _, err := loadCatalog(cfg, waitForACPSlot)
	if err != nil {
		return nil, err
	}
	ReconcileAccounts()
	return cloneModels(models), nil
}
