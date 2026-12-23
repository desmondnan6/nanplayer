package jarspider

import "testing"

// Allow the external integration test to cross the real source, library and
// playback packages while substituting only the Android native boundary.
func AcceptanceFixture(t *testing.T, factory func() (Bridge, error)) (string, []byte, []byte) {
	t.Helper()
	assets := cacheAssets(t)
	old := newBridge
	newBridge = factory
	t.Cleanup(func() { newBridge = old })
	return assets, cacheFixture(t, 1), cacheFixture(t, 2)
}
