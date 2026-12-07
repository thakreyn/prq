package main

import (
	"bytes"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thakreyn/prq/internal/ghsync"
)

func TestSyncDefault(t *testing.T) {
	cases := []struct {
		flagSet, flagValue bool
		env                string
		want, wantErr      bool
	}{
		{false, false, "", false, false},       // opt-in: off by default
		{true, true, "", true, false},          // -sync
		{true, false, "on", false, false},      // -sync=false wins over PRQ_SYNC
		{true, true, "off", true, false},       // -sync wins over PRQ_SYNC
		{false, false, "on", true, false},      // PRQ_SYNC when no flag
		{false, false, " TRUE ", true, false},  // case and space ignored
		{false, false, "1", true, false},       //
		{false, false, "off", false, false},    //
		{false, false, "no", false, false},     //
		{false, false, "maybe", false, true},   // unknown: off, with a warning
		{false, false, "ghp_xyz", false, true}, // not a token slot
	}
	for _, c := range cases {
		got, err := syncDefault(c.flagSet, c.flagValue, c.env)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("syncDefault(%v, %v, %q) = %v, %v; want %v, err %v", c.flagSet, c.flagValue, c.env, got, err, c.want, c.wantErr)
		}
	}
}

func TestSplitCommand(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"gh auth token", []string{"gh", "auth", "token"}},
		{"  /opt/homebrew/bin/gh   auth token ", []string{"/opt/homebrew/bin/gh", "auth", "token"}},
		{`"/Users/a b/bin/gh" auth token`, []string{"/Users/a b/bin/gh", "auth", "token"}},
		{`'/Users/a "b"/gh' auth`, []string{`/Users/a "b"/gh`, "auth"}},
		{`op read "op://vault/GitHub/token"`, []string{"op", "read", "op://vault/GitHub/token"}},
		{`gh ""`, []string{"gh", ""}},
	}
	for _, c := range cases {
		got, err := splitCommand(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitCommand(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"", "   ", `"gh auth token`, `gh 'auth`} {
		if got, err := splitCommand(bad); err == nil {
			t.Errorf("splitCommand(%q) = %q, want an error", bad, got)
		}
	}
}

func TestParseFlags(t *testing.T) {
	o, err := parseFlags(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.addr != "127.0.0.1:7777" || o.db != "~/.prq/prq.db" || o.sync || o.syncSet ||
		o.tokenCmd != "gh auth token" || o.syncInterval != 2*time.Minute || len(o.args) != 0 {
		t.Fatalf("defaults = %+v", o)
	}

	o, err = parseFlags([]string{"-addr", "127.0.0.1:9", "-sync=false", "-sync-interval", "5m", "-github-token-cmd", "/x/gh auth token"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.addr != "127.0.0.1:9" || o.sync || !o.syncSet || o.syncInterval != 5*time.Minute || o.tokenCmd != "/x/gh auth token" {
		t.Fatalf("parsed = %+v", o)
	}

	for _, args := range [][]string{
		{"sync", "check"},
		{"-db", "/tmp/x.db", "sync", "check"},
		{"sync", "check", "-db", "/tmp/x.db"},
		{"-sync", "sync", "check", "-db", "/tmp/x.db"},
	} {
		o, err := parseFlags(args, io.Discard)
		if err != nil || !reflect.DeepEqual(o.args, []string{"sync", "check"}) {
			t.Errorf("parseFlags(%q) = %+v, %v", args, o, err)
		}
	}

	for _, args := range [][]string{{"sync"}, {"sync", "status"}, {"serve"}, {"sync", "check", "extra"}, {"-nope"}} {
		if _, err := parseFlags(args, io.Discard); err == nil {
			t.Errorf("parseFlags(%q) accepted", args)
		}
	}
}

func TestPrintCheck(t *testing.T) {
	cases := []struct {
		st   ghsync.Status
		code int
		want []string
		not  []string
	}{
		{ghsync.Status{Code: "ok", Message: "Signed in to GitHub as me."}, 0,
			[]string{"GitHub sync check: ok (ok)\nSigned in to GitHub as me.\n"}, []string{"Fix", "More help"}},
		{ghsync.Status{Code: "token_invalid", Message: "Expired.", Fix: &ghsync.Fix{Command: "gh auth refresh"}}, 1,
			[]string{"problem (token_invalid)", "Fix: run   gh auth refresh\n", "More help: https://github.com/thakreyn/prq#github-sync"}, []string{"make install"}},
		{ghsync.Status{Code: "gh_missing", Message: "No gh.", Fix: &ghsync.Fix{Command: "brew install gh"}}, 1,
			[]string{"Fix: run   brew install gh\n", "then  make install"}, nil},
		{ghsync.Status{Code: "sso_required", Message: "SSO.", Fix: &ghsync.Fix{URL: "https://github.com/orgs/acme/sso"}}, 1,
			[]string{"Fix: open  https://github.com/orgs/acme/sso\n"}, []string{"Fix: run"}},
		{ghsync.Status{Code: "rate_limited", Message: "Paused."}, 1, []string{"problem (rate_limited)", "Paused."}, []string{"Fix"}},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		if code := printCheck(&buf, c.st); code != c.code {
			t.Errorf("%s: exit %d, want %d", c.st.Code, code, c.code)
		}
		for _, w := range c.want {
			if !strings.Contains(buf.String(), w) {
				t.Errorf("%s: output lacks %q:\n%s", c.st.Code, w, buf.String())
			}
		}
		for _, n := range c.not {
			if strings.Contains(buf.String(), n) {
				t.Errorf("%s: output has %q:\n%s", c.st.Code, n, buf.String())
			}
		}
	}
}
