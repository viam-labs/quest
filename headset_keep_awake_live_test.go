package questviammodule

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"go.viam.com/rdk/logging"
)

// TestLiveHeadsetWakeAndSleep wakes a real headset that nobody is wearing, checks
// that it stays awake, then lets it sleep again. It is skipped unless
// QUEST_LIVE_ADB=1, because it needs a Quest plugged in over USB, off your head.
//
//	QUEST_LIVE_ADB=1 go test -run TestLiveHeadsetWakeAndSleep -v .
func TestLiveHeadsetWakeAndSleep(t *testing.T) {
	if os.Getenv("QUEST_LIVE_ADB") != "1" {
		t.Skip("set QUEST_LIVE_ADB=1 with a Quest plugged in and off your head to run this")
	}
	ctx := context.Background()
	adb := newAdbRunner("")
	keep := newHeadsetKeepAwake(adb, time.Minute, logging.NewTestLogger(t))
	wakefulness := func() string {
		out, _ := adb(ctx, "shell", "dumpsys", "power")
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "mWakefulness=") {
				return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "mWakefulness="))
			}
		}
		return "unknown"
	}
	waitFor := func(want string, within time.Duration) bool {
		deadline := time.Now().Add(within)
		for time.Now().Before(deadline) {
			if wakefulness() == want {
				return true
			}
			time.Sleep(500 * time.Millisecond)
		}
		return false
	}

	t.Logf("before: %s", wakefulness())
	if err := keep.wake(ctx); err != nil {
		t.Fatal(err)
	}
	if !waitFor("Awake", 10*time.Second) {
		t.Fatalf("headset did not wake: %s", wakefulness())
	}
	// A headset woken without being worn normally sleeps again within seconds.
	time.Sleep(30 * time.Second)
	if state := wakefulness(); state != "Awake" {
		t.Fatalf("headset did not stay awake for 30 s: %s", state)
	}
	t.Log("stayed awake for 30 s with nobody wearing it")

	if err := keep.sleep(ctx); err != nil {
		t.Fatal(err)
	}
	if !waitFor("Asleep", 30*time.Second) {
		t.Fatalf("headset did not go back to sleep: %s", wakefulness())
	}
	t.Log("went back to sleep")
}
