package bolt

import "testing"

func FuzzPackStreamNeverPanics(f *testing.F) {
	for _, seed := range [][]byte{{0xC0}, {0x91, 0x01}, {0xA1, 0x81, 'x', 0xC3}, {0xB1, 'N', 0x00}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = NewUnpacker(data).ReadValue()
	})
}
