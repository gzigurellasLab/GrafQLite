package memlimit

import (
	"math"
	"runtime/debug"
	"strings"
	"testing"
)

func TestReserveFailsWithoutRoom(t *testing.T) {
	defer SetForTest(heapInUse() + 100<<20)()
	if err := Reserve(1 << 20); err != nil {
		t.Errorf("one MiB: %v", err)
	}
	err := Reserve(math.MaxUint64)
	if err == nil || !strings.HasPrefix(err.Error(), "cypher: The allocation of an extra 17179869184.0 GiB would use more than the limit") {
		t.Errorf("all addresses: %v", err)
	}
}

func TestReserveFailsWhenTheMemoryIsFull(t *testing.T) {
	defer SetForTest(1)()
	if err := Reserve(0); err == nil || !strings.HasPrefix(err.Error(), "cypher: The query needs too much memory.") {
		t.Errorf("got %v", err)
	}
}

func TestMemoryLimitOfGoLowersTheLimit(t *testing.T) {
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(1 << 30))
	if got := heapLimit(); got != 1<<30 {
		t.Errorf("limit %d, want 1 GiB", got)
	}
}
