package questviammodule

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"go.viam.com/rdk/logging"
)

// TestLiveAdbBridge runs the bridge against a real headset. It is skipped unless
// QUEST_LIVE_ADB=1, because it needs a Quest plugged in over USB with the app
// installed. It removes the headset's port bridges and stops the app first, then
// checks that the bridge restores both.
//
//	QUEST_LIVE_ADB=1 go test -run TestLiveAdbBridge -v .
func TestLiveAdbBridge(t *testing.T) {
	if os.Getenv("QUEST_LIVE_ADB") != "1" {
		t.Skip("set QUEST_LIVE_ADB=1 with a Quest plugged in to run this")
	}
	ctx := context.Background()
	adb := newAdbRunner("")
	out, err := adb(ctx, "devices")
	if err != nil {
		t.Fatalf("adb devices: %v", err)
	}
	serial, _ := parseAdbDevices(out)
	if serial == "" {
		t.Fatalf("no authorized headset: %s", out)
	}
	_, _ = adb(ctx, "-s", serial, "reverse", "--remove-all")
	_, _ = adb(ctx, "-s", serial, "shell", "am", "force-stop", QuestAppPackage)

	// A port of its own, so this does not clash with a module already listening
	// on the default port. The headset side of the bridge is still 9001.
	conf := StreamConfig{Port: 9107}
	stream, err := acquireSharedStream(conf, logging.NewTestLogger(t))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSharedStream(conf.addr())

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := adb(ctx, "-s", serial, "reverse", "--list")
		pid, _ := adb(ctx, "-s", serial, "shell", "pidof", QuestAppPackage)
		if strings.Contains(list, "tcp:9001") && strings.TrimSpace(pid) != "" {
			t.Logf("bridge restored: %s; app pid %s; status %q", strings.TrimSpace(list), strings.TrimSpace(pid), stream.bridge.status())
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("bridge or app not restored; status %q", stream.bridge.status())
}
