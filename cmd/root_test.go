package cmd

import (
	"reflect"
	"testing"
	"time"
)

func TestParseStringMap(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		expected  map[string]string
		wantError bool
	}{
		{
			name:     "empty string",
			raw:      "",
			expected: map[string]string{},
		},
		{
			name: "json object",
			raw:  `{"Authorization":"Bearer token","X-Scope-OrgID":"tenant-a"}`,
			expected: map[string]string{
				"Authorization": "Bearer token",
				"X-Scope-OrgID": "tenant-a",
			},
		},
		{
			name: "key value csv",
			raw:  "Authorization=Bearer token,X-Scope-OrgID=tenant-a",
			expected: map[string]string{
				"Authorization": "Bearer token",
				"X-Scope-OrgID": "tenant-a",
			},
		},
		{
			name:      "invalid pair",
			raw:       "Authorization",
			wantError: true,
		},
		{
			name:      "invalid json",
			raw:       `{"Authorization":123}`,
			wantError: true,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseStringMap(tt.raw)
			if tt.wantError {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}

			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			if !reflect.DeepEqual(got, tt.expected) {
				t.Fatalf("expected %+v, got %+v", tt.expected, got)
			}
		})
	}
}

func envFrom(env map[string]string) func(string) string {
	return func(name string) string { return env[name] }
}

func TestParseConfigDefaults(t *testing.T) {
	// An empty variable counts as unset.
	cfg, _, err := parseConfig(nil, envFrom(map[string]string{"MODE": "", "DEBUG": ""}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.mode != "http" || cfg.bindAddress != "0.0.0.0:9995" || cfg.debug || len(cfg.basicAuthUsers) != 0 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.otlp.Enabled || cfg.otlp.Mode != "immediate" || cfg.otlp.Interval != 15*time.Second || cfg.otlp.Timeout != 10*time.Second {
		t.Fatalf("unexpected OTLP defaults: %+v", cfg.otlp)
	}
}

func TestParseConfigEnvironment(t *testing.T) {
	cfg, _, err := parseConfig(nil, envFrom(map[string]string{
		"MODE":             "state",
		"BIND_ADDRESS":     "127.0.0.1:1",
		"DEBUG":            "1",
		"BASIC_AUTH_USERS": `{"admin":"$2b$12$hash"}`,
		"OTLP_ENABLED":     "true",
		"OTLP_ENDPOINT":    "http://example.test/metrics",
		"OTLP_INTERVAL":    "30s",
		"OTLP_TIMEOUT":     "5s",
		"OTLP_HEADERS":     "Authorization=Bearer a=b,X-Scope-OrgID=tenant-a",
		"OTLP_MODE":        "interval",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.mode != "state" || cfg.bindAddress != "127.0.0.1:1" || !cfg.debug {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if want := map[string]string{"admin": "$2b$12$hash"}; !reflect.DeepEqual(cfg.basicAuthUsers, want) {
		t.Fatalf("expected users %v, got %v", want, cfg.basicAuthUsers)
	}
	o := cfg.otlp
	if !o.Enabled || o.Endpoint != "http://example.test/metrics" || o.Interval != 30*time.Second || o.Timeout != 5*time.Second || o.Mode != "interval" {
		t.Fatalf("unexpected OTLP config: %+v", o)
	}
	if want := map[string]string{"Authorization": "Bearer a=b", "X-Scope-OrgID": "tenant-a"}; !reflect.DeepEqual(o.Headers, want) {
		t.Fatalf("expected headers %v, got %v", want, o.Headers)
	}
}

func TestParseConfigFlagsOverrideEnvironment(t *testing.T) {
	args := []string{"-m", "http", "--debug=false", "--basic-auth-users=admin=$2b$12$hash", "--otlp-headers", "A=1,B=2"}
	cfg, _, err := parseConfig(args, envFrom(map[string]string{
		"MODE":             "state",
		"DEBUG":            "true",
		"BASIC_AUTH_USERS": "other=hash",
		"OTLP_HEADERS":     "C=3",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.mode != "http" || cfg.debug {
		t.Fatalf("expected flags to win, got %+v", cfg)
	}
	if want := map[string]string{"admin": "$2b$12$hash"}; !reflect.DeepEqual(cfg.basicAuthUsers, want) {
		t.Fatalf("expected users %v, got %v", want, cfg.basicAuthUsers)
	}
	if want := map[string]string{"A": "1", "B": "2"}; !reflect.DeepEqual(cfg.otlp.Headers, want) {
		t.Fatalf("expected headers %v, got %v", want, cfg.otlp.Headers)
	}
}

func TestParseConfigInvalid(t *testing.T) {
	if _, _, err := parseConfig([]string{"--nope"}, envFrom(nil)); err == nil {
		t.Error("expected an error for an unknown flag")
	}
	for name, value := range map[string]string{
		"DEBUG":            "yes",
		"OTLP_INTERVAL":    "15",
		"BASIC_AUTH_USERS": "admin",
	} {
		if _, _, err := parseConfig(nil, envFrom(map[string]string{name: value})); err == nil {
			t.Errorf("expected an error for %s=%q", name, value)
		}
	}
}
