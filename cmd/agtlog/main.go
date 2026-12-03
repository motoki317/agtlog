package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/agents"
	machinecli "github.com/motoki317/agtlog/internal/cli"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/tui"
	"golang.org/x/term"
)

var version = "dev"

// defaultMaxProcs caps the default GOMAXPROCS because discovery can leave the
// runtime with an OS-thread pool sized for high-core machines. An explicitly set
// GOMAXPROCS, even an empty one, disables the cap.
const defaultMaxProcs = 8

func main() {
	capGOMAXPROCS(os.LookupEnv, runtime.GOMAXPROCS)
	ctx, stop := newApplicationContext()
	defer stop()
	err := executeWithDiagnostics(ctx, os.Args[1:], os.Stdout, os.Stderr, defaultRegistry)
	if err != nil {
		if status, ok := machinecli.ExitStatus(err); ok {
			os.Exit(status)
		}
		fmt.Fprintf(os.Stderr, "agtlog: %s\n", model.TerminalLine(err.Error(), 512))
		os.Exit(1)
	}
}

func capGOMAXPROCS(lookupEnv func(string) (string, bool), gomaxprocs func(int) int) {
	if _, set := lookupEnv("GOMAXPROCS"); set {
		return
	}
	if gomaxprocs(0) > defaultMaxProcs {
		gomaxprocs(defaultMaxProcs)
	}
}

func newApplicationContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

type userPricingError struct{ error }

func (err userPricingError) Unwrap() error { return err.error }

func defaultRegistry(ctx context.Context, options cliOptions) (*source.Registry, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	userPricingPath := filepath.Join(xdgAppDir(home, os.Getenv("XDG_CONFIG_HOME"), ".config"), "fallback-pricing.json")
	userPricing, err := cost.ReadUserPricing(userPricingPath)
	if err != nil {
		return nil, userPricingError{err}
	}
	cacheDir := xdgAppDir(home, os.Getenv("XDG_CACHE_HOME"), ".cache")
	definitions := agents.All()
	roots := make(map[model.AgentKind][]string, len(definitions))
	// agtlog never writes to agent log or configuration directories, so the cache
	// must not overlap a log root or the agent home above it.
	var cacheRoots []string
	for _, definition := range definitions {
		logRoots := definition.Roots(home, options.agentDirs.Resolve(definition))
		roots[definition.Kind] = logRoots
		for _, root := range logRoots {
			cacheRoots = append(cacheRoots, root, filepath.Dir(root))
		}
	}
	if resolved, ok := source.ResolveCacheDir(cacheDir, cacheRoots); ok {
		cacheDir = resolved
	} else {
		if options.refreshPrices {
			return nil, errors.New("cannot refresh prices: the cache directory overlaps an agent log or configuration directory, or could not be resolved: set XDG_CACHE_HOME to a separate directory")
		}
		cacheDir = ""
	}
	var table cost.Table
	if options.refreshPrices {
		table, err = cost.RefreshTable(ctx, cacheDir, userPricing)
	} else {
		table, err = cost.RuntimeTable(cacheDir, options.offline, userPricing)
	}
	if err != nil {
		return nil, err
	}
	calculator := cost.NewCalculator(table)
	var adapters []source.Source
	for _, definition := range definitions {
		if options.agent == "" || options.agent == string(definition.Kind) {
			adapters = append(adapters, definition.NewSource(calculator, roots[definition.Kind]))
		}
	}
	return source.NewRegistry(adapters, source.Options{CacheDir: cacheDir}), nil
}

// xdgAppDir ignores a relative XDG directory because the XDG Base Directory
// specification treats a relative path as invalid.
func xdgAppDir(home, xdg, fallback string) string {
	if !filepath.IsAbs(xdg) {
		xdg = filepath.Join(home, fallback)
	}
	return filepath.Join(xdg, "agtlog")
}

func run(ctx context.Context, args []string, output io.Writer, registry *source.Registry) error {
	return execute(ctx, args, output, func(context.Context, cliOptions) (*source.Registry, error) { return registry, nil })
}

type cliOptions struct {
	showVersion   bool
	help          bool
	offline       bool
	refreshPrices bool
	noWatch       bool
	agent         string
	theme         string
	agentDirs     machinecli.AgentDirs
}

type discoveryProgress struct {
	completed atomic.Int64
	total     atomic.Int64
	known     atomic.Bool
}

func (p *discoveryProgress) update(completed, total int) {
	p.total.Store(int64(total))
	p.known.Store(true)
	for current := p.completed.Load(); int64(completed) > current; current = p.completed.Load() {
		if p.completed.CompareAndSwap(current, int64(completed)) {
			break
		}
	}
}

func (p *discoveryProgress) snapshot() (completed, total int, known bool) {
	return int(p.completed.Load()), int(p.total.Load()), p.known.Load()
}

type tuiRunner func(context.Context, io.Reader, io.Writer, tui.Model, <-chan source.SessionUpdate) error

type registryFactory func(context.Context, cliOptions) (*source.Registry, error)

type discoveryResult struct {
	sessions []*model.Session
	err      error
}

func executeTUI(ctx context.Context, options cliOptions, input io.Reader, output io.Writer, registry *source.Registry, runner tuiRunner) error {
	theme, err := tui.ResolveTheme(options.theme)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	progress := &discoveryProgress{}
	discoveryRegistry := registry.WithDiscoveryProgress(progress.update)
	watchingRoots := 0
	if !options.noWatch {
		for _, root := range registry.Roots() {
			if info, statErr := os.Stat(root); statErr == nil && info.IsDir() {
				watchingRoots++
			}
		}
	}
	initial := tui.NewModelWithContextAndTheme(runCtx, nil, registry, theme).
		WithWatchingRoots(watchingRoots).
		WithDiscoveryProgress(progress.snapshot)
	updates := make(chan source.SessionUpdate, 16)
	backgroundDone := make(chan error, 1)
	go func() {
		backgroundDone <- discoverAndFollow(runCtx, registry, discoveryRegistry, !options.noWatch, updates)
	}()
	runnerErr := runner(runCtx, input, output, initial, updates)
	cancel()
	backgroundErr := <-backgroundDone
	if runnerErr != nil {
		return runnerErr
	}
	if backgroundErr != nil && !errors.Is(backgroundErr, context.Canceled) {
		return backgroundErr
	}
	return nil
}

func discoverAndFollow(ctx context.Context, registry, discoveryRegistry *source.Registry, watch bool, updates chan<- source.SessionUpdate) error {
	defer close(updates)
	startDiscovery := func(done chan struct{}) <-chan discoveryResult {
		results := make(chan discoveryResult, 1)
		go func() {
			sessions, discoverErr := discoveryRegistry.Discover(ctx)
			if done != nil {
				close(done)
			}
			results <- discoveryResult{sessions: sessions, err: discoverErr}
		}()
		return results
	}
	if !watch {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-startDiscovery(nil):
			if !sendSessionUpdate(ctx, updates, source.SessionUpdate{Sessions: result.sessions, DiscoveryComplete: true, DiscoveryErr: result.err}) {
				return ctx.Err()
			}
			return result.err
		}
	}

	initialDiscoveryDone := make(chan struct{})
	follower, err := registry.Follow(ctx, source.WatchOptions{InitialDiscoveryDone: initialDiscoveryDone})
	if err != nil {
		_ = sendSessionUpdate(ctx, updates, source.SessionUpdate{DiscoveryComplete: true, DiscoveryErr: err})
		return err
	}
	closeFollower := func() { _ = follower.Close() }
	results := startDiscovery(initialDiscoveryDone)

	followerUpdates := follower.Updates()
	for {
		select {
		case <-ctx.Done():
			closeFollower()
			return ctx.Err()
		case update, ok := <-followerUpdates:
			if !ok {
				result, received := receiveDiscoveryResult(ctx, results)
				if !received {
					closeFollower()
					return ctx.Err()
				}
				_ = sendSessionUpdate(ctx, updates, source.SessionUpdate{Sessions: result.sessions, DiscoveryComplete: true, DiscoveryErr: result.err})
				closeFollower()
				return result.err
			}
			if !sendSessionUpdate(ctx, updates, update) {
				closeFollower()
				return ctx.Err()
			}
		case result := <-results:
			followerOpen := true
			for range len(followerUpdates) {
				update, ok := <-followerUpdates
				if !ok {
					followerOpen = false
					break
				}
				if !sendSessionUpdate(ctx, updates, update) {
					closeFollower()
					return ctx.Err()
				}
			}
			if !sendSessionUpdate(ctx, updates, source.SessionUpdate{Sessions: result.sessions, DiscoveryComplete: true, DiscoveryErr: result.err}) {
				closeFollower()
				return ctx.Err()
			}
			if result.err != nil || !followerOpen {
				closeFollower()
				return result.err
			}
			for {
				select {
				case <-ctx.Done():
					closeFollower()
					return ctx.Err()
				case update, ok := <-followerUpdates:
					if !ok {
						closeFollower()
						return nil
					}
					if !sendSessionUpdate(ctx, updates, update) {
						closeFollower()
						return ctx.Err()
					}
				}
			}
		}
	}
}

func receiveDiscoveryResult(ctx context.Context, results <-chan discoveryResult) (discoveryResult, bool) {
	select {
	case <-ctx.Done():
		return discoveryResult{}, false
	case result := <-results:
		return result, true
	}
}

func sendSessionUpdate(ctx context.Context, output chan<- source.SessionUpdate, update source.SessionUpdate) bool {
	select {
	case output <- update:
		return true
	case <-ctx.Done():
		return false
	}
}

func parseOptions(args []string, output io.Writer) (cliOptions, error) {
	flags := flag.NewFlagSet("agtlog", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	showVersion := flags.Bool("version", false, "print version")
	offline := flags.Bool("offline", false, "skip the background price refresh")
	refreshPrices := flags.Bool("refresh-prices", false, "refresh cached prices before starting")
	noWatch := flags.Bool("no-watch", false, "disable live session following")
	agent := flags.String("agent", "", machinecli.AgentFlagUsage())
	theme := flags.String("theme", "", "color theme: default, nord, or dracula")
	agentDirs := machinecli.AddAgentDirFlags(flags)
	flags.Usage = func() {
		definitions := agents.All()
		var homeFlags []string
		for _, definition := range definitions {
			homeFlags = append(homeFlags, "[--"+definition.DirFlag()+" PATH]")
		}
		_, _ = fmt.Fprintf(output, "Usage: agtlog [--offline] [--refresh-prices] [--no-watch] [--agent %s] %s [--theme default|nord|dracula] [--version]\n", agents.Kinds("|"), strings.Join(homeFlags, " "))
		_, _ = fmt.Fprintln(output, "       agtlog list [flags]")
		_, _ = fmt.Fprintln(output, "       agtlog show <selector> [flags]")
		_, _ = fmt.Fprintln(output, "       agtlog search <pattern> [flags]")
		_, _ = fmt.Fprintln(output, "       agtlog <command> --help")
		_, _ = fmt.Fprintln(output, "  --agent           "+machinecli.AgentFlagUsage())
		for _, definition := range definitions {
			_, _ = fmt.Fprintf(output, "  %-18sadditional %s home (repeatable, overrides %s)\n", "--"+definition.DirFlag(), definition.Label, definition.DirsEnv())
		}
		_, _ = fmt.Fprintln(output, "                    AGTLOG_*_DIRS values use the same list separator as PATH")
		_, _ = fmt.Fprintln(output, "  --no-watch        disable live session following")
		_, _ = fmt.Fprintln(output, "  --offline         skip the background price refresh")
		_, _ = fmt.Fprintln(output, "  --refresh-prices  refresh cached prices before starting")
		_, _ = fmt.Fprintln(output, "  --theme           color theme: default, nord, or dracula")
		_, _ = fmt.Fprintln(output, "                    precedence: --theme > AGTLOG_THEME > default")
		_, _ = fmt.Fprintln(output, "                    a non-empty NO_COLOR forces mono")
		_, _ = fmt.Fprintln(output, "  --version         print version")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return cliOptions{help: true}, nil
		}
		return cliOptions{}, err
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return cliOptions{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *offline && *refreshPrices {
		flags.Usage()
		return cliOptions{}, fmt.Errorf("--offline and --refresh-prices cannot be used together")
	}
	if err := machinecli.ValidateAgentOptions(*agent, agentDirs); err != nil {
		flags.Usage()
		return cliOptions{}, err
	}
	return cliOptions{
		showVersion: *showVersion, offline: *offline, refreshPrices: *refreshPrices,
		noWatch: *noWatch, agent: *agent, theme: *theme,
		agentDirs: agentDirs,
	}, nil
}

func execute(ctx context.Context, args []string, output io.Writer, registryFactory registryFactory) error {
	return executeWithDiagnostics(ctx, args, output, output, registryFactory)
}

func executeWithDiagnostics(ctx context.Context, args []string, output, diagnostics io.Writer, factory registryFactory) error {
	return executeApplication(ctx, args, os.Stdin, output, diagnostics, factory, runBubbleTea)
}

func executeApplication(ctx context.Context, args []string, input io.Reader, output, diagnostics io.Writer, factory registryFactory, runner tuiRunner) error {
	if len(args) > 0 && machinecli.IsCommand(args[0]) {
		return machinecli.Execute(ctx, args, output, diagnostics, func(ctx context.Context, options machinecli.Options) (machinecli.Registry, error) {
			registry, err := factory(ctx, cliOptions{
				offline: options.Offline, refreshPrices: options.RefreshPrices, agent: options.Agent,
				agentDirs: options.AgentDirs,
			})
			var pricingErr userPricingError
			if errors.As(err, &pricingErr) {
				return nil, machinecli.UsageError(err.Error())
			}
			return registry, err
		})
	}
	var parsedOutput bytes.Buffer
	options, err := parseOptions(args, &parsedOutput)
	if options.help {
		_, copyErr := io.Copy(output, &parsedOutput)
		return copyErr
	}
	if err != nil {
		_, _ = io.Copy(diagnostics, &parsedOutput)
		return err
	}
	if options.showVersion {
		_, err := fmt.Fprintln(output, currentVersion())
		return err
	}
	if _, err := tui.ResolveTheme(options.theme); err != nil {
		return err
	}
	registry, err := factory(ctx, options)
	if err != nil {
		return err
	}
	return executeTUI(ctx, options, input, output, registry, runner)
}

func currentVersion() string {
	moduleVersion := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		moduleVersion = info.Main.Version
	}
	return resolveVersion(version, moduleVersion)
}

func resolveVersion(linked, module string) string {
	if linked != "dev" {
		return linked
	}
	if module != "" && module != "(devel)" {
		return module
	}
	return linked
}

func runBubbleTea(ctx context.Context, input io.Reader, output io.Writer, initial tui.Model, updates <-chan source.SessionUpdate) error {
	inputFD, inputIsFile := input.(interface{ Fd() uintptr })
	outputFD, outputIsFile := output.(interface{ Fd() uintptr })
	if !inputIsFile || !outputIsFile || !term.IsTerminal(int(inputFD.Fd())) || !term.IsTerminal(int(outputFD.Fd())) {
		for initial.DiscoveryInFlight() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case update, ok := <-updates:
				if !ok {
					return errors.New("session discovery ended before completion")
				}
				updated, _ := initial.Update(update)
				initial = updated.(tui.Model)
			}
		}
		if err := initial.DiscoveryError(); err != nil {
			return err
		}
		_, err := fmt.Fprintln(output, ansi.Strip(initial.StaticView()))
		return err
	}
	program := newBubbleTeaProgram(ctx, input, output, initial)
	done := make(chan struct{})
	var group sync.WaitGroup
	if updates != nil {
		group.Add(1)
		go func() {
			defer group.Done()
			for {
				select {
				case <-done:
					return
				case update, ok := <-updates:
					if !ok {
						return
					}
					program.Send(update)
				}
			}
		}()
	}
	_, err := program.Run()
	close(done)
	group.Wait()
	return err
}

func newBubbleTeaProgram(ctx context.Context, input io.Reader, output io.Writer, initial tea.Model) *tea.Program {
	return tea.NewProgram(initial, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithContext(ctx), tea.WithInput(input), tea.WithOutput(output))
}
