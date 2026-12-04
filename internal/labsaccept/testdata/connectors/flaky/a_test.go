package fixture

import (
	"os"
	"path/filepath"
	"testing"
)

// Passes on the first execution in a TMPDIR and fails on the second.
func TestAcceptance(t *testing.T) {
	marker := filepath.Join(os.TempDir(), "seen")
	t.Run("TestSource_Open", func(t *testing.T) {
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("second run")
		}
		_ = os.WriteFile(marker, []byte("x"), 0o644)
	})
}
