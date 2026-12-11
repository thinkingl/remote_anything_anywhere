package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func envOf(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestResolvePrecedence(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		opts Options
		env  map[string]string
		want string
	}{
		{
			name: "flag wins over everything",
			opts: Options{DataDir: "/tmp/from-flag", Instance: "work"},
			env:  map[string]string{EnvDataDir: "/tmp/from-env"},
			want: "/tmp/from-flag",
		},
		{
			name: "env beats instance",
			opts: Options{Instance: "work"},
			env:  map[string]string{EnvDataDir: "/tmp/from-env"},
			want: "/tmp/from-env",
		},
		{
			name: "named instance nests under the default root",
			opts: Options{Instance: "work"},
			env:  map[string]string{"XDG_DATA_HOME": "/xdg/data"},
			want: "/xdg/data/raa/instances/work",
		},
		{
			name: "default instance stays at the root",
			opts: Options{Instance: DefaultInstance},
			env:  map[string]string{"XDG_DATA_HOME": "/xdg/data"},
			want: "/xdg/data/raa",
		},
		{
			name: "relative XDG_DATA_HOME is ignored per spec",
			opts: Options{},
			env:  map[string]string{"XDG_DATA_HOME": "relative/path"},
			want: filepath.Join(home, ".local", "share", "raa"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Getenv = envOf(tc.env)
			got, err := Resolve(tc.opts)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got.DataRoot != tc.want {
				t.Fatalf("DataRoot = %q, want %q", got.DataRoot, tc.want)
			}
		})
	}
}

func TestResolveRejectsBadInstanceNames(t *testing.T) {
	for _, name := range []string{"Work", "../escape", "a/b", "", "x"} {
		if name == "" {
			continue // empty means default, which is valid
		}
		_, err := Resolve(Options{Instance: name, Getenv: envOf(map[string]string{"XDG_DATA_HOME": "/xdg"})})
		if name == "x" {
			if err != nil {
				t.Fatalf("single-character instance should be valid: %v", err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("instance %q was accepted", name)
		}
	}
}

func TestEnsureLayoutCreatesPrivateDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "nested", "root")
	if err := EnsureLayout(Layout{DataRoot: root}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("mode = %04o, want 0700", mode)
	}
}
