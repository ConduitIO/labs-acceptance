package fixture

import "testing"

func TestAcceptance(t *testing.T) {
	t.Run("TestSource_Open", func(t *testing.T) {})
	t.Run("TestSource_Configure_Success", func(t *testing.T) { t.Skip("needs credentials") })
	// The SDK's integrity tests, passing, so the waived node sits in a real suite instance.
	for _, n := range []string{"TestSource_Open_ResumeAtPositionSnapshot", "TestSource_Open_ResumeAtPositionCDC",
		"TestSource_Read_Success", "TestSource_Read_Timeout", "TestDestination_Write_Success"} {
		t.Run(n, func(t *testing.T) {})
	}
}
