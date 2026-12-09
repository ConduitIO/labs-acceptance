package fixture

import (
	"os"
	"testing"
)

// Skips unless the manifest handed it FIXTURE_ADDR, like the labs connectors that read
// their service address from the environment.
func TestAcceptance(t *testing.T) {
	if os.Getenv("FIXTURE_ADDR") != "localhost:1" {
		t.Skip("FIXTURE_ADDR env var must be set")
	}
	if os.Getenv("GITHUB_TOKEN") != "" || os.Getenv("ACTIONS_RUNTIME_TOKEN") != "" {
		t.Fatal("the runner leaked a token into the test environment")
	}
	t.Run("TestSource_Open", func(t *testing.T) {})
	t.Run("TestDestination_Write", func(t *testing.T) {})
}
