package fixture

import "testing"

func TestAcceptance(t *testing.T) {
	t.Run("TestSource_Open", func(t *testing.T) {})
	t.Run("TestSource_Read", func(t *testing.T) { t.Skip("needs credentials") })
}
