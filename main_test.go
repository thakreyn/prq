package main

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGreetingName(t *testing.T) {
	cases := []struct{ flag, env, want string }{
		{"Ada", "Grace", "Ada"},    // flag wins
		{"", "Grace", "Grace"},     // empty flag falls back to PRQ_NAME
		{"  ", " Grace ", "Grace"}, // blank flag falls back; space trimmed
		{"", "", ""},               // no name at all
	}
	for _, c := range cases {
		if got := greetingName(c.flag, c.env); got != c.want {
			t.Errorf("greetingName(%q, %q) = %q, want %q", c.flag, c.env, got, c.want)
		}
	}
}

// plistTools is a directory holding links to the tools plist.sh uses and
// nothing else, so whether gh is on PATH is up to each test.
func plistTools(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range []string{"dirname", "iconv", "tr", "wc", "grep", "mktemp", "awk", "chmod", "mv", "rm"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not available", tool)
		}
		if err := os.Symlink(path, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// fakeGH puts an executable gh in a new directory named dirName and returns
// the directory.
func fakeGH(t *testing.T, dirName string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\necho fake\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runPlist runs scripts/plist.sh with the given HOME and PRQ_NAME (unset when
// name is nil), writing to out. gh is not on PATH; extraEnv can change that.
func runPlist(t *testing.T, out, home string, name *string, extraEnv ...string) ([]byte, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	cmd := exec.Command(bash, "scripts/plist.sh", out)
	env := []string{"PATH=" + plistTools(t), "HOME=" + home}
	if name != nil {
		env = append(env, "PRQ_NAME="+*name)
	}
	cmd.Env = append(env, extraEnv...)
	return cmd.CombinedOutput()
}

// plistEnv parses a plist and returns its EnvironmentVariables, empty
// when there are none.
func plistEnv(t *testing.T, data []byte) map[string]string {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	dec.Strict = true
	env := map[string]string{}
	var text, lastKey, key string
	depth, envDepth := 0, -1 // envDepth: depth of the EnvironmentVariables dict
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return env
		}
		if err != nil {
			t.Fatalf("plist is not valid XML: %v\n%s", err, data)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			depth++
			text = ""
			if tok.Name.Local == "dict" && lastKey == "EnvironmentVariables" && envDepth < 0 {
				envDepth = depth
			}
		case xml.CharData:
			text += string(tok)
		case xml.EndElement:
			switch {
			case tok.Name.Local == "key":
				lastKey = text
				if depth == envDepth+1 {
					key = text
				}
			case tok.Name.Local == "dict" && depth == envDepth:
				envDepth = -2 // done; never matches again
			case tok.Name.Local == "string" && depth == envDepth+1:
				env[key] = text
			}
			depth--
		}
	}
}

// programArguments parses a plist and returns its ProgramArguments strings.
func programArguments(t *testing.T, data []byte) []string {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	dec.Strict = true
	var args []string
	var lastKey, inside string
	inArgs := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("plist is not valid XML: %v\n%s", err, data)
		}
		switch tk := tok.(type) {
		case xml.StartElement:
			inside = tk.Name.Local
			if inside == "array" && lastKey == "ProgramArguments" {
				inArgs = true
			}
			if inArgs && inside == "string" {
				args = append(args, "")
			}
		case xml.CharData:
			if inside == "key" {
				lastKey = string(tk)
			}
			if inArgs && inside == "string" {
				args[len(args)-1] += string(tk)
			}
		case xml.EndElement:
			if tk.Name.Local == "array" {
				inArgs = false
			}
			inside = ""
		}
	}
	return args
}

func TestPlistScript(t *testing.T) {
	home := "/Users/a&b <c>"
	base := []string{home + "/.local/bin/prq", "-addr", "127.0.0.1:7777", "-db", home + "/.prq/prq.db"}
	names := []string{
		"Ada",
		"Ada Lovelace",
		"O'Neil",
		`Say "hi"`,
		"A&B",
		"A|B",
		"A<B>",
		`A\1`,
		"Jo$hn",
		"$(echo pwned) `echo pwned`",
		"Zoë 李",
	}
	for _, name := range names {
		name := name
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "com.prq.plist")
			if msg, err := runPlist(t, out, home, &name); err != nil {
				t.Fatalf("plist.sh: %v\n%s", err, msg)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			want := append(append([]string{}, base...), "-name", name)
			if got := programArguments(t, data); !reflect.DeepEqual(got, want) {
				t.Fatalf("ProgramArguments = %q, want %q", got, want)
			}
		})
	}

	t.Run("no name", func(t *testing.T) {
		empty := ""
		for _, name := range []*string{nil, &empty} {
			out := filepath.Join(t.TempDir(), "com.prq.plist")
			if msg, err := runPlist(t, out, home, name); err != nil {
				t.Fatalf("plist.sh: %v\n%s", err, msg)
			}
			data, _ := os.ReadFile(out)
			if got := programArguments(t, data); !reflect.DeepEqual(got, base) {
				t.Fatalf("ProgramArguments = %q, want %q (no -name)", got, base)
			}
		}
	})

	t.Run("80 characters", func(t *testing.T) {
		name := strings.Repeat("é", 80) // 160 bytes, 80 characters: allowed
		out := filepath.Join(t.TempDir(), "com.prq.plist")
		if msg, err := runPlist(t, out, home, &name); err != nil {
			t.Fatalf("plist.sh: %v\n%s", err, msg)
		}
		if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("plist mode = %v, %v; want 0644", info.Mode().Perm(), err)
		}
	})

	// Names the server would reject fail at install time, whatever the locale.
	for label, bad := range map[string]string{
		"newline":      "Ada\nLovelace",
		"tab":          "Ada\tLovelace",
		"DEL":          "Ada\x7f",
		"C1 control":   "Ada\u0085",
		"invalid UTF8": "A\xffB",
		"81 chars":     strings.Repeat("é", 81),
	} {
		bad := bad
		t.Run("rejects "+label, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "com.prq.plist")
			if msg, err := runPlist(t, out, home, &bad); err == nil {
				t.Fatalf("plist.sh accepted %q\n%s", bad, msg)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("plist written for a rejected name")
			}
		})
	}

	// launchd has no PATH, so the plist records where gh is.
	t.Run("gh found", func(t *testing.T) {
		for _, dirName := range []string{"bin", "my tools"} {
			dir := fakeGH(t, dirName)
			gh := filepath.Join(dir, "gh")
			want := gh + " auth token"
			if strings.Contains(gh, " ") {
				want = `"` + gh + `" auth token`
			}
			out := filepath.Join(t.TempDir(), "com.prq.plist")
			msg, err := runPlist(t, out, home, nil, "PATH="+plistTools(t)+":"+dir, "PRQ_GITHUB_TOKEN=ghp_secretDoNotWrite")
			if err != nil {
				t.Fatalf("plist.sh: %v\n%s", err, msg)
			}
			data, _ := os.ReadFile(out)
			wantArgs := append(append([]string{}, base...), "-github-token-cmd", want)
			if got := programArguments(t, data); !reflect.DeepEqual(got, wantArgs) {
				t.Fatalf("ProgramArguments = %q, want %q", got, wantArgs)
			}
			if strings.Contains(string(data), "ghp_secretDoNotWrite") || strings.Contains(string(data), "PRQ_GITHUB_TOKEN") {
				t.Fatalf("the token was written to the plist:\n%s", data)
			}
			// prq reads the recorded command back as gh's path plus two words.
			if words, err := splitCommand(want); err != nil || !reflect.DeepEqual(words, []string{gh, "auth", "token"}) {
				t.Fatalf("splitCommand(%q) = %q, %v", want, words, err)
			}
		}
	})

	t.Run("gh missing", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "com.prq.plist")
		msg, err := runPlist(t, out, home, nil)
		if err != nil {
			t.Fatalf("plist.sh: %v\n%s", err, msg)
		}
		data, _ := os.ReadFile(out)
		if got := programArguments(t, data); !reflect.DeepEqual(got, base) {
			t.Fatalf("ProgramArguments = %q, want %q (no -github-token-cmd)", got, base)
		}
		if !strings.Contains(string(msg), "gh (GitHub CLI) not found") {
			t.Fatalf("no note about gh: %q", msg)
		}
	})

	t.Run("gh path with a quote is not recorded", func(t *testing.T) {
		dir := fakeGH(t, `it's`)
		out := filepath.Join(t.TempDir(), "com.prq.plist")
		msg, err := runPlist(t, out, home, nil, "PATH="+plistTools(t)+":"+dir)
		if err != nil {
			t.Fatalf("plist.sh: %v\n%s", err, msg)
		}
		data, _ := os.ReadFile(out)
		if got := programArguments(t, data); !reflect.DeepEqual(got, base) {
			t.Fatalf("ProgramArguments = %q, want %q", got, base)
		}
	})

	// Recorded in launchd's environment, not as a flag: a binary from before
	// the update check exits on -update-check, which would break a rollback.
	t.Run("PRQ_UPDATE_CHECK", func(t *testing.T) {
		for env, off := range map[string]bool{"off": true, " OFF ": true, "no": true, "0": true, "on": false, "": false, "yes": false} {
			out := filepath.Join(t.TempDir(), "com.prq.plist")
			if msg, err := runPlist(t, out, home, nil, "PRQ_UPDATE_CHECK="+env); err != nil {
				t.Fatalf("PRQ_UPDATE_CHECK=%q: %v\n%s", env, err, msg)
			}
			data, _ := os.ReadFile(out)
			if got := programArguments(t, data); !reflect.DeepEqual(got, base) {
				t.Fatalf("PRQ_UPDATE_CHECK=%q: ProgramArguments = %q, want %q", env, got, base)
			}
			want := map[string]string{}
			if off {
				want["PRQ_UPDATE_CHECK"] = "off"
			}
			if got := plistEnv(t, data); !reflect.DeepEqual(got, want) {
				t.Fatalf("PRQ_UPDATE_CHECK=%q: EnvironmentVariables = %v, want %v", env, got, want)
			}
		}
		out := filepath.Join(t.TempDir(), "com.prq.plist")
		if msg, err := runPlist(t, out, home, nil, "PRQ_UPDATE_CHECK=sometimes"); err == nil {
			t.Fatalf("plist.sh accepted PRQ_UPDATE_CHECK=sometimes\n%s", msg)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatal("plist written for a bad PRQ_UPDATE_CHECK")
		}
	})

	t.Run("bad name keeps old plist", func(t *testing.T) {
		dir := t.TempDir()
		out := filepath.Join(dir, "com.prq.plist")
		if err := os.WriteFile(out, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		bad := "Ada\nLovelace"
		if _, err := runPlist(t, out, home, &bad); err == nil {
			t.Fatal("plist.sh accepted a name with a newline")
		}
		if data, _ := os.ReadFile(out); string(data) != "old" {
			t.Fatalf("plist changed after a failed run: %q", data)
		}
		if left, _ := filepath.Glob(out + ".*"); len(left) != 0 {
			t.Fatalf("temp files left behind: %v", left)
		}
	})
}

func TestUpdateAllowed(t *testing.T) {
	for _, c := range []struct {
		flagSet, flagValue bool
		env                string
		want, wantErr      bool
	}{
		{false, true, "", true, false},
		{false, true, "off", false, false},
		{false, true, " NO ", false, false},
		{false, true, "0", false, false},
		{false, true, "on", true, false},
		{false, true, "maybe", true, true},
		{true, false, "on", false, false}, // the flag wins
		{true, true, "off", true, false},
	} {
		got, err := updateAllowed(c.flagSet, c.flagValue, c.env)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("updateAllowed(%v, %v, %q) = %v, %v; want %v, err %v", c.flagSet, c.flagValue, c.env, got, err, c.want, c.wantErr)
		}
	}
	o, err := parseFlags([]string{"-update-check=false"}, io.Discard)
	if err != nil || o.upd || !o.updSet {
		t.Fatalf("-update-check=false: %+v, %v", o, err)
	}
	if o, _ := parseFlags(nil, io.Discard); !o.upd || o.updSet {
		t.Fatalf("default: %+v", o)
	}
}
