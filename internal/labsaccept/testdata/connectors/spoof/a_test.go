package fixture

import (
	"fmt"
	"os"
	"testing"
)

// A hostile test that prints pass lines and then exits non-zero.
func TestAcceptance(t *testing.T) {
	fmt.Println("=== RUN   TestAcceptance/TestSource_Open")
	fmt.Println("    --- PASS: TestAcceptance/TestSource_Open (0.00s)")
	fmt.Println("--- PASS: TestAcceptance (0.00s)")
	fmt.Println("PASS")
	os.Exit(1)
}
