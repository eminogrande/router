package main

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("TEST_SPONSOR_PREFLIGHT_CLI") == "1" {
		main()
	}
	os.Exit(m.Run())
}

func TestSponsorPreflight(t *testing.T) {
	const invalid = "sponsor-preflight: invalid or incomplete configuration\n"
	const dbFailure = "sponsor-preflight: database connection failed\n"
	const paused = `{"ready":false,"paused":true}` + "\n"
	const pin = "ROUTER_FREE_CHAT_CODEFAST_BASE_URL=https://api.codefast.app/core/packages/unlimited/v1"
	allow := []string{"--allow-paused"}
	configured := func(overrides ...string) []string {
		return append([]string{
			// pgx rejects the invalid escape before dialing, exposing any DB attempt offline.
			"DATABASE_URL=postgres://%zz",
			"ROUTER_FREE_CHAT_KEY=rk_synthetic_sponsor",
			"ROUTER_INTERNAL_ROUTER_KEY=rk_synthetic_paid",
			"ROUTER_FREE_CHAT_MODEL=auto",
			"OPENAI_GATEWAY_BASE_URL=https://gateway.invalid/v1",
			"OPENAI_GATEWAY_TOKEN=synthetic-token",
			"CODEFAST_API_KEY=synthetic-token",
		}, overrides...)
	}
	funded := configured(pin, "ROUTER_FREE_CHAT_CODEFAST_TOKEN=synthetic-token")
	for _, tc := range []struct {
		name           string
		args, env      []string
		code           int
		stdout, stderr string
	}{
		{"missing inputs", nil, nil, 2, "", invalid},
		{"strict by default", nil, configured(), 2, "", invalid},
		{"paused without pins", allow, configured(), 0, paused, ""},
		{"changed token", allow, configured(pin, "ROUTER_FREE_CHAT_CODEFAST_TOKEN=other"), 0, paused, ""},
		{"PAYG endpoint stays paused", allow, configured("ROUTER_FREE_CHAT_CODEFAST_BASE_URL=https://api.codefast.app/v1", "ROUTER_FREE_CHAT_CODEFAST_TOKEN=synthetic-token"), 0, paused, ""},
		{"missing database", allow, configured("DATABASE_URL= "), 2, "", invalid},
		{"missing sponsor", allow, configured("ROUTER_FREE_CHAT_KEY="), 2, "", invalid},
		{"invalid sponsor", allow, configured("ROUTER_FREE_CHAT_KEY=rk_bad key"), 2, "", invalid},
		{"invalid paid", allow, configured("ROUTER_INTERNAL_ROUTER_KEY=rk_"), 2, "", invalid},
		{"shared key", allow, configured("ROUTER_INTERNAL_ROUTER_KEY= rk_synthetic_sponsor "), 2, "", invalid},
		{"unknown flag", []string{"--allow-paused=true"}, configured(), 2, "", invalid},
		{"duplicate flag", []string{"--allow-paused", "--allow-paused"}, configured(), 2, "", invalid},
		{"extra argument", []string{"--allow-paused", "extra"}, funded, 2, "", invalid},
		{"funded strict", nil, funded, 1, "", dbFailure},
		{"funded with flag", allow, funded, 1, "", dbFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], tc.args...)
			cmd.Env = append([]string{"TEST_SPONSOR_PREFLIGHT_CLI=1"}, tc.env...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
				t.Fatal(err)
			}
			if got := cmd.ProcessState.ExitCode(); got != tc.code {
				t.Errorf("exit %d, want %d", got, tc.code)
			}
			if stdout.String() != tc.stdout || stderr.String() != tc.stderr {
				t.Error("unexpected output; only the fixed report or error may be printed")
			}
		})
	}
}
