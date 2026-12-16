package file

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/nite-coder/blackbear/pkg/cast"
	"github.com/nite-coder/blackbear/pkg/config"
	"go.yaml.in/yaml/v4"
)

type ConfigType string

const (
	ConfigTypeYAML ConfigType = "yaml"
	ConfigTypeJSON ConfigType = "json"

	// DefaultWatchDebounce is the default trailing quiet period used by Watch.
	DefaultWatchDebounce = 2 * time.Second
)

// ErrNotLoaded is returned when DecodeStrict is called before any content has been successfully loaded.
var ErrNotLoaded = errors.New("config: file provider not loaded")

// ErrWatchEnded is wrapped by fatal watch termination errors reported via WatchOptions.OnError
// and returned by FileProvider.WatchErr after Done closes.
var ErrWatchEnded = errors.New("config: watch ended")

type watchState uint8

const (
	watchIdle watchState = iota
	watchRunning
	watchStopped
)

type dirWatcher interface {
	Add(name string) error
	Remove(name string) error
	Close() error
	Events() <-chan fsnotify.Event
	Errors() <-chan error
}

type fsnotifyWatcher struct {
	watcher *fsnotify.Watcher
}

func newFSNotifyWatcher() (dirWatcher, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &fsnotifyWatcher{watcher: watcher}, nil
}

func (w *fsnotifyWatcher) Add(name string) error {
	return w.watcher.Add(name)
}

func (w *fsnotifyWatcher) Remove(name string) error {
	return w.watcher.Remove(name)
}

func (w *fsnotifyWatcher) Close() error {
	return w.watcher.Close()
}

func (w *fsnotifyWatcher) Events() <-chan fsnotify.Event {
	return w.watcher.Events
}

func (w *fsnotifyWatcher) Errors() <-chan error {
	return w.watcher.Errors
}

// WatchOptions configures FileProvider.Watch.
type WatchOptions struct {
	// Debounce is the trailing quiet period after the last matching event before reloading.
	// Non-positive values default to DefaultWatchDebounce.
	Debounce time.Duration
	// Logger receives watch errors when non-nil.
	Logger *slog.Logger
	// OnError is called whenever a watcher or reload error occurs, if non-nil.
	// Fatal watch errors that terminate watching wrap ErrWatchEnded; non-fatal errors do not.
	OnError func(error)
}

type FileProvider struct {
	rwMutex     sync.RWMutex
	loadMu      sync.Mutex
	watchMu     sync.Mutex
	eventMu     sync.Mutex
	cbMu        sync.Mutex
	content     []byte
	contentHash string
	configPath  string
	configName  string
	configType  ConfigType
	paths       []string
	cache       map[string]interface{}
	eventChan   chan bool
	eventClosed bool
	watchState  watchState
	watchErr    error
	doneChan    chan struct{}
	newWatcher  func() (dirWatcher, error)
}

func New() *FileProvider {
	return &FileProvider{
		content:    []byte{},
		configName: "app.yml",
		configType: ConfigTypeYAML,
		cache:      map[string]interface{}{},
		eventChan:  make(chan bool, 1),
		doneChan:   make(chan struct{}),
	}
}

func (p *FileProvider) Content() string {
	p.rwMutex.RLock()
	defer p.rwMutex.RUnlock()
	return string(p.content)
}

// DecodeStrict decodes the most recently successfully loaded raw content into target using a
// go.yaml.in/yaml/v4 Decoder with KnownFields(true). Because YAML is a superset of JSON, JSON
// content is decoded with the same strict YAML decoder.
//
// If the loaded content is empty (or contains only whitespace/comments so the YAML decoder
// returns io.EOF), DecodeStrict leaves target unchanged and returns nil. It returns ErrNotLoaded
// if no content has been successfully loaded yet, and returns an error if target is not a
// non-nil pointer. Any other YAML decode error (including line numbers and type details) is
// returned as-is.
func (p *FileProvider) DecodeStrict(target any) error {
	if p == nil {
		return ErrNotLoaded
	}
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("config: decode target must be a non-nil pointer")
	}

	p.rwMutex.RLock()
	loaded := len(p.contentHash) > 0
	raw := bytes.Clone(p.content)
	p.rwMutex.RUnlock()

	if !loaded {
		return ErrNotLoaded
	}

	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(target); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return nil
}

// NotifyChange return a channel and notify you when file be changed.
func (p *FileProvider) NotifyChange() chan bool {
	return p.eventChan
}

// Done returns a channel that is closed after the watcher goroutine has exited.
func (p *FileProvider) Done() <-chan struct{} {
	return p.doneChan
}

// WatchErr returns the fatal error that terminated Watch after Done has closed, or nil if
// Watch has not ended yet or exited due to caller cancellation (stop or ctx.Done).
// Once Done is closed, WatchErr returns the final watch error without data races.
func (p *FileProvider) WatchErr() error {
	if p == nil {
		return nil
	}
	select {
	case <-p.doneChan:
	default:
		return nil
	}
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	return p.watchErr
}

// ConfigName return config file name.  The default config file name is "app.yml"
func (p *FileProvider) ConfigName() string {
	p.rwMutex.RLock()
	defer p.rwMutex.RUnlock()
	return p.configName
}

// SetConfigName set a config file name.  The default config file name is "app.yml"
func (p *FileProvider) SetConfigName(configName string) {
	p.rwMutex.Lock()
	defer p.rwMutex.Unlock()
	if len(p.configName) == 0 {
		return
	}
	p.configName = configName
}

// ConfigType set the config encoding type.  Default is "YAML".  `YAML`, `JSON` are supported
func (p *FileProvider) ConfigType() ConfigType {
	p.rwMutex.RLock()
	defer p.rwMutex.RUnlock()
	return p.configType
}

// SetConfigType set the config encoding type.  Default is "YAML".  `YAML`, `JSON` are supported
func (p *FileProvider) SetConfigType(configType ConfigType) {
	p.rwMutex.Lock()
	defer p.rwMutex.Unlock()
	p.configType = configType
}

// AddPath adds a path to look for config file.  Please don't include filename. Directory only
func (p *FileProvider) AddPath(path string) {
	p.rwMutex.Lock()
	defer p.rwMutex.Unlock()
	p.paths = append(p.paths, path)
}

// Load initialize this package. It will load config into cache and get ready to work.  However,
// if the config file was not found, `ErrFileNotFound` will be returned
func (p *FileProvider) Load() error {
	_, err := p.load()
	return err
}

func (p *FileProvider) load() (bool, error) {
	p.loadMu.Lock()
	defer p.loadMu.Unlock()

	p.rwMutex.RLock()
	configPath := p.configPath
	p.rwMutex.RUnlock()

	if len(configPath) == 0 {
		var err error
		configPath, err = p.getConfigPath()
		if err != nil {
			return false, err
		}
	}

	rawContent, err := os.ReadFile(filepath.Clean(configPath))
	if err != nil {
		return false, fmt.Errorf("config: read file error: %w", err)
	}

	newHash := hashBytes(rawContent)

	p.rwMutex.RLock()
	oldHash := p.contentHash
	configType := p.configType
	p.rwMutex.RUnlock()

	if len(oldHash) > 0 && oldHash == newHash {
		return false, nil
	}

	newCache, err := decodeToMap(configType, rawContent)
	if err != nil {
		return false, err
	}

	p.rwMutex.Lock()
	p.content = rawContent
	p.contentHash = newHash
	p.cache = newCache
	p.rwMutex.Unlock()

	return true, nil
}

// LoadContent reads the content as config file
func (p *FileProvider) LoadContent(content string) error {
	p.loadMu.Lock()
	defer p.loadMu.Unlock()

	rawContent := []byte(strings.TrimSpace(content))

	p.rwMutex.RLock()
	configType := p.configType
	p.rwMutex.RUnlock()

	newCache, err := decodeToMap(configType, rawContent)
	if err != nil {
		return err
	}

	p.rwMutex.Lock()
	p.content = rawContent
	p.contentHash = hashBytes(rawContent)
	p.cache = newCache
	p.rwMutex.Unlock()

	return nil
}

func hashBytes(data []byte) string {
	hasher := sha256.New()
	hasher.Write(data)
	return base64.URLEncoding.EncodeToString(hasher.Sum(nil))
}

func decodeToMap(configType ConfigType, content []byte) (map[string]interface{}, error) {
	newCache := map[string]interface{}{}
	switch configType {
	case ConfigTypeYAML:
		if err := yaml.Unmarshal(content, &newCache); err != nil {
			return nil, fmt.Errorf("config: yaml unmarshal failed. err: %w", err)
		}
	case ConfigTypeJSON:
		if err := json.Unmarshal(content, &newCache); err != nil {
			return nil, fmt.Errorf("config: json unmarshal failed. err: %w", err)
		}
	default:
		return nil, config.ErrConfigTypeNotSupport
	}

	if newCache == nil {
		newCache = map[string]interface{}{}
	}
	return newCache, nil
}

func (p *FileProvider) addDefaultPathsLocked() error {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}

	p.paths = append(p.paths, filepath.Join(wd, "config"), wd)

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	exeDir := filepath.Dir(exePath)
	p.paths = append(p.paths, filepath.Join(exeDir, "config"), exeDir)
	return nil
}

func (p *FileProvider) getConfigPath() (string, error) {
	p.rwMutex.Lock()
	if len(p.paths) == 0 {
		if err := p.addDefaultPathsLocked(); err != nil {
			p.rwMutex.Unlock()
			return "", err
		}
	}
	paths := append([]string(nil), p.paths...)
	configName := p.configName
	p.rwMutex.Unlock()

	configPath := ""
	for idx, path := range paths {
		if len(path) == 0 {
			continue
		}

		configPath = filepath.Clean(filepath.Join(path, configName))
		_, err := os.Stat(configPath)

		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if (idx + 1) == len(paths) {
					return "", fmt.Errorf("%w.  Directories are %v, ConfigName is %s", config.ErrFileNotFound, paths, configName)
				}

				continue
			}

			return "", err
		}

		return configPath, nil
	}

	return "", fmt.Errorf("%w.  Directories are %v, ConfigName is %s", config.ErrFileNotFound, paths, configName)
}

func (p *FileProvider) Get(key string) (interface{}, error) {
	p.rwMutex.RLock()
	defer p.rwMutex.RUnlock()

	if len(key) == 0 {
		return p.cache, nil
	}

	var lastOne, found bool
	keys := strings.Split(key, ".")
	var temp interface{}

	temp = p.cache

	for idx, key := range keys {
		if idx == len(keys)-1 {
			lastOne = true
		}

		if temp == nil {
			return nil, config.ErrKeyNotFound
		}

		myMap, ok := temp.(map[string]interface{})

		if ok {
			temp, found = myMap[key]

			if !found {
				return nil, config.ErrKeyNotFound
			}

			if lastOne {
				return temp, nil
			}

			continue

		}

		myArray, ok := temp.([]interface{})

		if ok {
			arIdx, err := cast.ToInt(key)

			if err != nil {
				return nil, config.ErrKeyNotFound
			}

			if arIdx >= len(myArray) {
				return nil, config.ErrKeyNotFound
			}

			temp = myArray[arIdx]

			if lastOne {
				return temp, nil
			}

			continue
		}

		if temp != nil {
			return temp, nil
		}
	}

	return nil, config.ErrKeyNotFound
}

// Watch watches the directory of the resolved config file and its symlink target directory
// (if different), re-resolving symlinks on changes, and reloads the file on matching events
// until ctx is canceled, the config link directory is removed, a non-overflow watcher error
// occurs, the watcher channels close unexpectedly, or the returned stop function is called.
// Overflow errors (fsnotify.ErrEventOverflow) are reported and trigger symlink re-resolution
// and a reload without stopping the watch. Fatal errors that terminate watching wrap
// ErrWatchEnded when reported via OnError and are available from WatchErr after Done closes;
// caller stop or context cancellation leaves WatchErr nil. Passing a nil ctx returns an error.
// The returned stop function cancels watching immediately without waiting; wait on Done()
// outside any callback for the watcher goroutine to exit.
func (p *FileProvider) Watch(ctx context.Context, opts WatchOptions) (func(), error) {
	if ctx == nil {
		return nil, errors.New("config: nil context")
	}

	configPath, err := p.getConfigPath()
	if err != nil {
		return nil, err
	}

	p.watchMu.Lock()
	defer p.watchMu.Unlock()

	switch p.watchState {
	case watchRunning:
		return nil, errors.New("config: file watcher already running")
	case watchStopped:
		return nil, errors.New("config: file watcher already stopped")
	case watchIdle:
	}

	newW := p.newWatcher
	if newW == nil {
		newW = newFSNotifyWatcher
	}
	watcher, err := newW()
	if err != nil {
		return nil, err
	}

	targets, err := initWatchTargets(configPath, watcher)
	if err != nil {
		_ = watcher.Close()
		return nil, err
	}

	p.rwMutex.Lock()
	p.configPath = configPath
	p.rwMutex.Unlock()

	debounce := effectiveDebounce(opts.Debounce)

	watchCtx, cancel := context.WithCancel(ctx)
	p.watchState = watchRunning

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			p.cbMu.Lock()
			cancel()
			p.cbMu.Unlock()
		})
	}

	go p.watchLoop(watchCtx, watcher, targets, debounce, opts)

	return stop, nil
}

// WatchConfig starts watching the config file using a background context and default options.
func (p *FileProvider) WatchConfig() error {
	_, err := p.Watch(context.Background(), WatchOptions{})
	return err
}

func effectiveDebounce(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultWatchDebounce
	}
	return d
}

type watchTargets struct {
	linkPath         string
	linkDir          string
	linkName         string
	targetPath       string
	targetName       string
	watchedTargetDir string
	targetInLinkDir  bool
	isSymlink        bool
	resolveFailed    bool
}

func initWatchTargets(configPath string, watcher dirWatcher) (*watchTargets, error) {
	linkPath := filepath.Clean(configPath)
	linkDir := filepath.Dir(linkPath)
	linkName := filepath.Base(linkPath)

	linfo, err := os.Lstat(linkPath)
	if err != nil {
		return nil, err
	}
	isSymlink := linfo.Mode()&os.ModeSymlink != 0

	resolved, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		return nil, err
	}
	targetPath := filepath.Clean(resolved)
	targetDir := filepath.Dir(targetPath)
	targetName := filepath.Base(targetPath)

	if err := watcher.Add(linkDir); err != nil {
		return nil, err
	}

	targetInLinkDir := sameDir(linkDir, targetDir)
	watchedTargetDir := ""
	if !targetInLinkDir {
		if err := watcher.Add(targetDir); err != nil {
			return nil, err
		}
		watchedTargetDir = targetDir
	}

	return &watchTargets{
		linkPath:         linkPath,
		linkDir:          linkDir,
		linkName:         linkName,
		targetPath:       targetPath,
		targetName:       targetName,
		watchedTargetDir: watchedTargetDir,
		targetInLinkDir:  targetInLinkDir,
		isSymlink:        isSymlink,
	}, nil
}

func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	infoA, errA := os.Stat(a)
	if errA != nil {
		return false
	}
	infoB, errB := os.Stat(b)
	if errB != nil {
		return false
	}
	return os.SameFile(infoA, infoB)
}

func (t *watchTargets) reResolve(watcher dirWatcher) (changed bool, swapErr error, resolveErr error) {
	resolved, err := filepath.EvalSymlinks(t.linkPath)
	if err != nil {
		return false, nil, err
	}
	resolved = filepath.Clean(resolved)

	newTargetDir := filepath.Dir(resolved)
	newTargetInLinkDir := sameDir(t.linkDir, newTargetDir)
	newWatchedDir := ""
	if !newTargetInLinkDir {
		newWatchedDir = newTargetDir
	}

	if newWatchedDir != t.watchedTargetDir {
		if newWatchedDir != "" {
			if addErr := watcher.Add(newWatchedDir); addErr != nil {
				return false, addErr, nil
			}
		}
		if t.watchedTargetDir != "" {
			_ = watcher.Remove(t.watchedTargetDir)
		}
		t.watchedTargetDir = newWatchedDir
	}

	changed = resolved != t.targetPath || t.resolveFailed
	t.resolveFailed = false
	t.targetInLinkDir = newTargetInLinkDir
	t.targetPath = resolved
	t.targetName = filepath.Base(resolved)

	return changed, nil, nil
}

func (t *watchTargets) handleEvent(event fsnotify.Event, watcher dirWatcher) (reload bool, err error) {
	if !hasWatchableOp(event) {
		return false, nil
	}

	cleanName := filepath.Clean(event.Name)
	dir := filepath.Dir(cleanName)
	base := filepath.Base(cleanName)

	if dir == t.linkDir {
		direct := base == t.linkName || base == "..data"
		if direct || event.Has(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) {
			wasFailed := t.resolveFailed
			changed, swapErr, resolveErr := t.reResolve(watcher)
			if swapErr != nil {
				t.resolveFailed = true
				if !wasFailed {
					return false, swapErr
				}
				return false, nil
			}
			if resolveErr != nil {
				if !t.isSymlink {
					return direct, nil
				}
				t.resolveFailed = true
				if !wasFailed || (direct && event.Has(fsnotify.Create|fsnotify.Rename|fsnotify.Write)) {
					return false, resolveErr
				}
				return false, nil
			}
			if direct || changed {
				return true, nil
			}
		}

		return t.targetInLinkDir && base == t.targetName, nil
	}

	if t.watchedTargetDir != "" && dir == t.watchedTargetDir {
		return base == t.targetName, nil
	}

	return false, nil
}

func (p *FileProvider) watchLoop(
	ctx context.Context,
	watcher dirWatcher,
	targets *watchTargets,
	debounce time.Duration,
	opts WatchOptions,
) {
	var endErr error
	defer close(p.doneChan)
	defer func() {
		p.watchMu.Lock()
		p.watchErr = endErr
		p.watchState = watchStopped
		p.watchMu.Unlock()
		p.closeEventChan()
		_ = watcher.Close()
	}()

	var timer *time.Timer
	var timerC <-chan time.Time
	defer func() {
		if timer != nil {
			stopAndDrainTimer(timer)
		}
	}()

	events := watcher.Events()
	errs := watcher.Errors()

	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				endErr = p.reportFatalError(ctx, opts, fmt.Errorf("%w: watcher closed", ErrWatchEnded))
				return
			}
			if isWatchedDirRemoved(event, targets.linkDir) {
				endErr = p.reportFatalError(ctx, opts, fmt.Errorf("%w: watch directory removed: %s", ErrWatchEnded, targets.linkDir))
				return
			}
			if targets.watchedTargetDir != "" && isWatchedDirRemoved(event, targets.watchedTargetDir) {
				removedDir := targets.watchedTargetDir
				_ = watcher.Remove(removedDir)
				targets.watchedTargetDir = ""
				targets.resolveFailed = true
				if timer != nil {
					stopAndDrainTimer(timer)
					timerC = nil
				}
				p.reportWatchError(ctx, opts, fmt.Errorf("config: watch target directory removed: %s", removedDir))
				continue
			}
			reload, watchErr := targets.handleEvent(event, watcher)
			if watchErr != nil {
				p.reportWatchError(ctx, opts, watchErr)
			}
			if !reload {
				continue
			}
			timer = resetDebounceTimer(timer, debounce)
			timerC = timer.C
		case err, ok := <-errs:
			if !ok {
				endErr = p.reportFatalError(ctx, opts, fmt.Errorf("%w: watcher closed", ErrWatchEnded))
				return
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				p.reportWatchError(ctx, opts, err)
				_, swapErr, resolveErr := targets.reResolve(watcher)
				if swapErr != nil {
					targets.resolveFailed = true
					p.reportWatchError(ctx, opts, swapErr)
					continue
				}
				if resolveErr != nil {
					if targets.isSymlink {
						targets.resolveFailed = true
						p.reportWatchError(ctx, opts, resolveErr)
						continue
					}
					timer = resetDebounceTimer(timer, debounce)
					timerC = timer.C
					continue
				}
				timer = resetDebounceTimer(timer, debounce)
				timerC = timer.C
				continue
			}
			endErr = p.reportFatalError(ctx, opts, wrapWatchEndedError(err))
			return
		case <-timerC:
			timerC = nil
			changed, err := p.load()
			if err != nil {
				p.reportWatchError(ctx, opts, err)
				continue
			}
			if changed {
				p.emitChange(ctx)
			}
		}
	}
}

func resetDebounceTimer(timer *time.Timer, debounce time.Duration) *time.Timer {
	if timer == nil {
		return time.NewTimer(debounce)
	}
	stopAndDrainTimer(timer)
	timer.Reset(debounce)
	return timer
}

func stopAndDrainTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func isWatchedDirRemoved(event fsnotify.Event, watchDir string) bool {
	if !event.Has(fsnotify.Remove) && !event.Has(fsnotify.Rename) {
		return false
	}
	return filepath.Clean(event.Name) == watchDir
}

func hasWatchableOp(event fsnotify.Event) bool {
	return event.Has(fsnotify.Write) || event.Has(fsnotify.Create) || event.Has(fsnotify.Rename) || event.Has(fsnotify.Remove)
}

func wrapWatchEndedError(err error) error {
	if err == nil {
		return ErrWatchEnded
	}
	return fmt.Errorf("%w: %w", ErrWatchEnded, err)
}

func (p *FileProvider) reportFatalError(ctx context.Context, opts WatchOptions, err error) error {
	if p.reportWatchError(ctx, opts, err) {
		return err
	}
	return nil
}

func (p *FileProvider) reportWatchError(ctx context.Context, opts WatchOptions, err error) bool {
	p.cbMu.Lock()
	if ctx.Err() != nil {
		p.cbMu.Unlock()
		return false
	}
	logger := opts.Logger
	onError := opts.OnError
	p.cbMu.Unlock()

	if logger != nil {
		logger.Error("config watch error", "error", err)
	}
	if onError != nil {
		onError(err)
	}
	return true
}

func (p *FileProvider) emitChange(ctx context.Context) {
	p.eventMu.Lock()
	defer p.eventMu.Unlock()

	if p.eventClosed || ctx.Err() != nil {
		return
	}

	select {
	case p.eventChan <- true:
	case <-ctx.Done():
	default:
	}
}

func (p *FileProvider) closeEventChan() {
	p.eventMu.Lock()
	if !p.eventClosed {
		p.eventClosed = true
		close(p.eventChan)
	}
	p.eventMu.Unlock()
}
