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

// runPlist runs scripts/plist.sh with the given HOME and PRQ_NAME (unset when
// name is nil), writing to out.
func runPlist(t *testing.T, out, home string, name *string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	cmd := exec.Command("bash", "scripts/plist.sh", out)
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	if name != nil {
		env = append(env, "PRQ_NAME="+*name)
	}
	cmd.Env = env
	return cmd.CombinedOutput()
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
