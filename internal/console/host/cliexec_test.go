package host

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// CLIExec is docker compose exec of the CLI with the arguments unchanged:
// -T without a terminal, and after remote with TLS the admin URL and CA.
func TestCLIExec(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	h := New(t.TempDir())
	args := []string{"keys", "list", "--json", "a b"}
	path, argv, err := h.CLIExec(args, false)
	if err != nil || path != filepath.Join(bin, "docker") ||
		!slices.Equal(argv, []string{"docker", "compose", "exec", "-T", "stargaite", "/stargaite", "keys", "list", "--json", "a b"}) {
		t.Fatalf("no terminal: %q %q %v", path, argv, err)
	}
	override := OverrideMarker + "\n# setup: tls=self-signed\n# setup: tls_name=localhost\n# setup: tls_ca=cert.pem\nservices: {}\n"
	if err := os.WriteFile(filepath.Join(h.Dir, "compose.override.yaml"), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}
	_, argv, err = h.CLIExec(args, true)
	if want := []string{"docker", "compose", "exec", "-e", "STARGAITE_ADMIN_URL=https://localhost:4001", "-e", "SSL_CERT_FILE=/tls/cert.pem",
		"stargaite", "/stargaite", "keys", "list", "--json", "a b"}; err != nil || !slices.Equal(argv, want) {
		t.Fatalf("terminal, TLS: %q, want %q, %v", argv, want, err)
	}
}
