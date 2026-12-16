package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/RonaldPhilipsen/gaggiuino-exporter/build"
	gaggiuino "github.com/RonaldPhilipsen/gaggiuino-exporter/gagguino"
	"github.com/spf13/pflag"
)

const (
	appName        = "gaggiuino_exporter"
	appDescription = "Prometheus exporter for Gaggiuino espresso machine."
	defaultBaseURL = "http://gaggiuino.local"
)

type config struct {
	help           bool
	mode           string
	bindAddress    string
	basicAuthUsers map[string]string
	debug          bool
	otlp           gaggiuino.OTLPOptions
}

func newFlagSet(cfg *config) *pflag.FlagSet {
	flags := pflag.NewFlagSet(appName, pflag.ContinueOnError)
	flags.BoolVarP(&cfg.help, "help", "h", false, "help for "+appName)
	flags.StringVarP(&cfg.mode, "mode", "m", "http", "Expose method - either 'state' or 'http'")
	flags.StringVarP(&cfg.bindAddress, "bind-address", "b", "0.0.0.0:9995", "Address to bind to")
	flags.StringToStringVar(&cfg.basicAuthUsers, "basic-auth-users", map[string]string{}, "Basic Auth users and their passwords as bcrypt hashes")
	flags.BoolVar(&cfg.debug, "debug", false, "Enable verbose debug logging (websocket messages, polling, decoded fields)")

	flags.BoolVar(&cfg.otlp.Enabled, "otlp-enabled", false, "Enable OpenTelemetry OTLP metrics export")
	flags.StringVar(&cfg.otlp.Endpoint, "otlp-endpoint", "http://localhost:8429/opentelemetry/v1/metrics", "OTLP HTTP endpoint")
	flags.DurationVar(&cfg.otlp.Interval, "otlp-interval", 15*time.Second, "Interval for OTLP metric export")
	flags.DurationVar(&cfg.otlp.Timeout, "otlp-timeout", 10*time.Second, "Timeout for OTLP export requests")
	flags.StringToStringVar(&cfg.otlp.Headers, "otlp-headers", map[string]string{}, "Headers for OTLP export requests")
	flags.StringVar(&cfg.otlp.Mode, "otlp-mode", gaggiuino.OTLPModeImmediate, "OTLP export mode: 'interval' polls on a ticker, 'immediate' streams metrics as new data arrives")
	return flags
}

// parseConfig resolves every option from its flag, then from its environment
// variable (--bind-address reads BIND_ADDRESS), then from its default. An
// empty environment variable counts as unset.
func parseConfig(args []string, getenv func(string) string) (config, *pflag.FlagSet, error) {
	var cfg config
	flags := newFlagSet(&cfg)
	if err := flags.Parse(args); err != nil {
		return cfg, flags, err
	}

	var errs []error
	flags.VisitAll(func(f *pflag.Flag) {
		if f.Changed || f.Name == "help" {
			return
		}
		name := strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_"))
		raw := getenv(name)
		if raw == "" {
			return
		}

		var err error
		switch f.Name {
		case "basic-auth-users":
			cfg.basicAuthUsers, err = parseStringMap(raw)
		case "otlp-headers":
			cfg.otlp.Headers = parseOTLPHeadersOrWarn(raw)
		default:
			err = f.Value.Set(raw)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid environment variable %s: %w", name, err))
		}
	})
	return cfg, flags, errors.Join(errs...)
}

func run(cfg config) error {
	printHeader()

	gaggiuino.SetDebug(cfg.debug)

	baseURL, err := getBaseURL()
	if err != nil {
		return err
	}
	gaggiuino.Logger.Debug("resolved config",
		"mode", cfg.mode,
		"bind-address", cfg.bindAddress,
		"basic-auth-users", len(cfg.basicAuthUsers),
	)
	ctx := context.Background()

	if cfg.mode == "state" {
		lastShotID, err := gaggiuino.GetLastShotWithContext(ctx, baseURL)
		if err != nil {
			return fmt.Errorf("get last shot ID: %w", err)
		}
		state, err := gaggiuino.GetStateWithContext(ctx, baseURL)
		if err != nil {
			return fmt.Errorf("get state: %w", err)
		}
		stateJSON, err := json.Marshal(state)
		if err != nil {
			return fmt.Errorf("marshal state: %w", err)
		}
		gaggiuino.Logger.Info("current state", "state", string(stateJSON), "lastShotID", lastShotID)
		return nil
	}

	// TODO: Log all shots to Postgres
	e := gaggiuino.NewExporter(baseURL, cfg.basicAuthUsers, cfg.otlp)
	e.RunServer(cfg.bindAddress)
	return nil
}

func parseOTLPHeadersOrWarn(raw string) map[string]string {
	headers, err := parseStringMap(raw)
	if err != nil {
		gaggiuino.Logger.Warn("invalid otlp headers format", "error", err)
		return map[string]string{}
	}
	return headers
}

// parseStringMap parses a JSON object or comma-separated key=value pairs.
func parseStringMap(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]string{}, nil
	}

	if strings.HasPrefix(trimmed, "{") {
		headers := map[string]string{}
		if err := json.Unmarshal([]byte(trimmed), &headers); err != nil {
			return nil, fmt.Errorf("expected JSON object or key=value pairs: %w", err)
		}
		return headers, nil
	}

	headers := map[string]string{}
	for i, part := range strings.Split(trimmed, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			return nil, fmt.Errorf("entry %d is not a key=value pair", i+1)
		}

		key := strings.TrimSpace(kv[0])
		value := strings.TrimSpace(kv[1])
		if key == "" || value == "" {
			return nil, fmt.Errorf("entry %d is not a key=value pair", i+1)
		}

		headers[key] = value
	}

	return headers, nil
}

func getBaseURL() (string, error) {
	rawBaseURL := os.Getenv("GAGGIUINO_BASE_URL")
	if rawBaseURL == "" {
		gaggiuino.Logger.Info("using default base URL", "baseURL", defaultBaseURL)
		return defaultBaseURL, nil
	}

	parsedURL, err := url.Parse(rawBaseURL)
	if err != nil || parsedURL.Scheme == "" || parsedURL.Host == "" {
		return "", fmt.Errorf("invalid GAGGIUINO_BASE_URL %q", rawBaseURL)
	}

	gaggiuino.Logger.Info("using base URL from env", "scheme", parsedURL.Scheme, "host", parsedURL.Host)
	return parsedURL.String(), nil
}

func printHeader() {
	gaggiuino.Logger.Info("gaggiuino-exporter",
		"version", build.BuildVersion,
		"sha1", build.BuildCommitSha,
		"go", runtime.Version(),
		"goos", runtime.GOOS,
		"goarch", runtime.GOARCH,
	)
}

func printUsage(w io.Writer, flags *pflag.FlagSet) {
	fmt.Fprintf(w, "Usage:\n  %s [flags]\n\nFlags:\n%s", appName, flags.FlagUsages())
}

func Execute() {
	cfg, flags, err := parseConfig(os.Args[1:], os.Getenv)
	if err != nil {
		printUsage(os.Stderr, flags)
		fmt.Fprintln(os.Stderr, "\nError:", err)
		os.Exit(1)
	}
	if cfg.help {
		fmt.Printf("%s\n\n", appDescription)
		printUsage(os.Stdout, flags)
		return
	}
	if err := run(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
