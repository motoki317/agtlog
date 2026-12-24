package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/agents"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

type Registry interface {
	DiscoverWithDiagnostics(context.Context) ([]*model.Session, []source.DiscoveryDiagnostic, error)
	LoadDetail(context.Context, *model.Session) error
}

type nodeDetailRegistry interface {
	LoadNodeDetail(context.Context, *model.Session) error
}

type detailReleaser interface {
	ReleaseNodeDetail(*model.Session)
}

type commandDiagnostic struct {
	agent model.AgentKind
	path  string
	err   error
	code  string
	// node is set only for an unaddressable session.
	node graphNode
}

func commandDiagnostics(diagnostics []source.DiscoveryDiagnostic) []commandDiagnostic {
	result := make([]commandDiagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		result = append(result, commandDiagnostic{
			agent: diagnostic.Agent,
			path:  diagnostic.Path,
			err:   diagnostic.Err,
			code:  "unreadable_session",
		})
	}
	return result
}

func loadNodeDetail(ctx context.Context, registry Registry, session *model.Session) error {
	if nodeRegistry, ok := registry.(nodeDetailRegistry); ok {
		return nodeRegistry.LoadNodeDetail(ctx, session)
	}
	return registry.LoadDetail(ctx, session)
}

type Options struct {
	Offline       bool
	RefreshPrices bool
	Agent         string
	AgentDirs     AgentDirs
}

type AgentDirs map[model.AgentKind][]string

func AgentFlagUsage() string {
	return "limit sessions to " + agents.Kinds(" or ")
}

func AddAgentDirFlags(flags *flag.FlagSet) AgentDirs {
	dirs := make(AgentDirs)
	for _, definition := range agents.All() {
		usage := fmt.Sprintf("additional %s home (repeatable, overrides %s path list)", definition.Label, definition.DirsEnv())
		flags.Func(definition.DirFlag(), usage, func(value string) error {
			dirs[definition.Kind] = append(dirs[definition.Kind], value)
			return nil
		})
	}
	return dirs
}

func (dirs AgentDirs) Resolve(definition agents.Definition) []string {
	return ResolveDirs(dirs[definition.Kind], os.Getenv(definition.DirsEnv()))
}

func ParseDirList(value string) []string {
	var dirs []string
	for _, dir := range filepath.SplitList(value) {
		if dir = strings.TrimSpace(dir); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func ResolveDirs(explicit []string, environment string) []string {
	if len(explicit) > 0 {
		return append([]string(nil), explicit...)
	}
	return ParseDirList(environment)
}

func ValidateAgentOptions(agent string, dirs AgentDirs) error {
	if agent != "" && !agents.Contains(model.AgentKind(agent)) {
		return fmt.Errorf("invalid agent %q: use %s", agent, agents.Kinds(" or "))
	}
	for _, definition := range agents.All() {
		if agent != "" && agent != string(definition.Kind) {
			continue
		}
		if err := validateDirs(definition.Kind, dirs.Resolve(definition)); err != nil {
			return err
		}
	}
	return nil
}

func validateDirs(agent model.AgentKind, dirs []string) error {
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s home does not exist: %s", agent, dir)
		}
		if err != nil {
			return fmt.Errorf("inspect %s home %s: %w", agent, dir, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s home is not a directory: %s", agent, dir)
		}
	}
	return nil
}

type RegistryFactory func(context.Context, Options) (Registry, error)

type ExitError struct {
	Status int
	Detail ErrorDetail
}

func (e *ExitError) Error() string {
	return e.Detail.Message
}

func ExitStatus(err error) (int, bool) {
	var exit *ExitError
	if errors.As(err, &exit) {
		return exit.Status, true
	}
	return 0, false
}

type commonOptions struct {
	offline       bool
	refreshPrices bool
	agent         string
	format        string
	agentDirs     AgentDirs
}

func IsCommand(value string) bool {
	return value == "list" || value == "show" || value == "search"
}

func Execute(ctx context.Context, args []string, stdout, stderr io.Writer, factory RegistryFactory) error {
	if len(args) == 0 || !IsCommand(args[0]) {
		return errors.New("CLI command is missing")
	}
	var response any
	var format string
	var err error
	switch args[0] {
	case "list":
		response, format, err = runList(ctx, args[1:], stdout, factory)
	case "show":
		response, format, err = runShow(ctx, args[1:], stdout, factory)
	case "search":
		response, format, err = runSearch(ctx, args[1:], stdout, factory)
	}
	if err != nil {
		var exit *ExitError
		if !errors.As(err, &exit) {
			exit = runtimeError("internal", err.Error())
		}
		if writeErr := writeJSON(stderr, ErrorResponse{SchemaVersion: SchemaVersion, Error: exit.Detail}); writeErr != nil {
			return writeErr
		}
		return exit
	}
	if response == nil {
		return nil
	}
	if format == "text" {
		return writeText(stdout, response)
	}
	return writeJSON(stdout, response)
}

func addCommonFlags(flags *flag.FlagSet, options *commonOptions) {
	flags.BoolVar(&options.offline, "offline", false, "use only cached and embedded prices (the subcommand default)")
	flags.BoolVar(&options.refreshPrices, "refresh-prices", false, "refresh cached prices before running")
	flags.StringVar(&options.agent, "agent", "", AgentFlagUsage())
	flags.StringVar(&options.format, "format", "json", "output format: json or text")
	options.agentDirs = AddAgentDirFlags(flags)
}

func (options commonOptions) validate() error {
	if options.offline && options.refreshPrices {
		return UsageError("--offline and --refresh-prices cannot be used together")
	}
	if err := ValidateAgentOptions(options.agent, options.agentDirs); err != nil {
		return UsageError(err.Error())
	}
	if options.format != "json" && options.format != "text" {
		return UsageError(fmt.Sprintf("invalid format %q: use json or text", options.format))
	}
	return nil
}

func (options commonOptions) registryOptions() Options {
	return Options{
		// Subcommands never start a background price refresh. See
		// docs/ADR/20260805-machine-readable-cli.md.
		Offline:       !options.refreshPrices,
		RefreshPrices: options.refreshPrices,
		Agent:         options.agent,
		AgentDirs:     options.agentDirs,
	}
}

func parseFlexible(flags *flag.FlagSet, args []string, operand string) ([]string, error) {
	operands := 0
	if operand != "" {
		operands = 1
	}
	flagArgs := make([]string, 0, len(args))
	positionals := make([]string, 0, operands)
	parsing := true
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if parsing && argument == "--" {
			parsing = false
			continue
		}
		if parsing && (argument == "-h" || argument == "--help") {
			flags.Usage()
			return nil, flag.ErrHelp
		}
		if parsing && strings.HasPrefix(argument, "-") && argument != "-" {
			flagArgs = append(flagArgs, argument)
			name, hasValue := flagName(argument)
			value := flags.Lookup(name)
			if value != nil && !hasValue && !isBoolFlag(value.Value) {
				if index+1 >= len(args) {
					return nil, UsageError(fmt.Sprintf("flag needs an argument: -%s", name))
				}
				index++
				flagArgs = append(flagArgs, args[index])
			}
			continue
		}
		positionals = append(positionals, argument)
	}
	// FlagSet.Parse prints usage on every parse error, and usage goes to stdout,
	// which only a response or requested help may use.
	usage := flags.Usage
	flags.Usage = func() {}
	err := flags.Parse(flagArgs)
	flags.Usage = usage
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage()
			return nil, flag.ErrHelp
		}
		return nil, UsageError(err.Error())
	}
	if len(positionals) != operands {
		if len(positionals) < operands {
			return nil, UsageError("missing " + operand)
		}
		return nil, UsageError(fmt.Sprintf("unexpected argument %q", positionals[operands]))
	}
	return positionals, nil
}

func flagName(argument string) (string, bool) {
	name := strings.TrimLeft(argument, "-")
	if index := strings.IndexByte(name, '='); index >= 0 {
		return name[:index], true
	}
	return name, false
}

func isBoolFlag(value flag.Value) bool {
	getter, ok := value.(interface{ IsBoolFlag() bool })
	return ok && getter.IsBoolFlag()
}

func newFlagSet(name string, output io.Writer, usage func(io.Writer)) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {
		usage(output)
		flags.SetOutput(output)
		flags.PrintDefaults()
		flags.SetOutput(io.Discard)
	}
	return flags
}

type updateWindow struct {
	since time.Time
	until time.Time
}

func parseUpdateWindow(since, until string, now time.Time, location *time.Location) (updateWindow, error) {
	var window updateWindow
	var err error
	if since != "" {
		if window.since, err = parseTimeFilter(since, now, location); err != nil {
			return updateWindow{}, err
		}
	}
	if until != "" {
		if window.until, err = parseTimeFilter(until, now, location); err != nil {
			return updateWindow{}, err
		}
	}
	return window, nil
}

func (window updateWindow) contains(value time.Time) bool {
	return (window.since.IsZero() || !value.Before(window.since)) && (window.until.IsZero() || !value.After(window.until))
}

func parseTimeFilter(value string, now time.Time, location *time.Location) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed, nil
	}
	if parsed, err := time.ParseInLocation(time.DateOnly, value, location); err == nil {
		return parsed, nil
	}
	duration, err := relativeDuration(value)
	if err != nil {
		return time.Time{}, UsageError(fmt.Sprintf("invalid time %q: use an RFC 3339 timestamp, a YYYY-MM-DD date, or a duration such as 7d or 24h", value))
	}
	return now.Add(-duration), nil
}

func relativeDuration(value string) (time.Duration, error) {
	if strings.HasSuffix(value, "d") {
		days, err := strconv.ParseFloat(strings.TrimSuffix(value, "d"), 64)
		nanos := days * float64(24*time.Hour)
		if err == nil && nanos >= 1 && nanos < 1<<63 {
			return time.Duration(nanos), nil
		}
		return 0, errors.New("invalid duration")
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return 0, errors.New("invalid duration")
	}
	return duration, nil
}

func cwdContains(root, candidate string) bool {
	if candidate == "" {
		return false
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	candidate, err = filepath.Abs(candidate)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(candidate))
	return err == nil && (relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func discoveryWarnings(diagnostics []commandDiagnostic) []Warning {
	warnings := make([]Warning, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		code := diagnostic.code
		verb := "read"
		if code == "unaddressable_session" {
			verb = "address"
		}
		warnings = append(warnings, Warning{
			Code:    code,
			Message: fmt.Sprintf("could not %s %s session: %v", verb, diagnostic.agent, diagnostic.err),
			Path:    diagnostic.path,
		})
	}
	return nonNil(warnings)
}

func UsageError(message string) *ExitError {
	return &ExitError{Status: 2, Detail: ErrorDetail{Code: "usage", Message: message}}
}

func runtimeError(code, message string) *ExitError {
	return &ExitError{Status: 1, Detail: ErrorDetail{Code: code, Message: message}}
}

func resolutionError(code, message string, candidates []ErrorCandidate) *ExitError {
	return &ExitError{Status: 3, Detail: ErrorDetail{Code: code, Message: message, Candidates: candidates}}
}

func writeJSON(output io.Writer, value any) error {
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}
