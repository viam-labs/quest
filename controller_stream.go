package questviammodule

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"

	"go.viam.com/rdk/logging"
)

const (
	// DefaultPort is the TCP port the Quest app connects to. The Quest refuses to
	// bind port 9000 for `adb reverse`, so the app and this module use 9001.
	DefaultPort = 9001
	// DefaultHost only accepts local connections. `adb reverse` delivers the
	// headset's connection to localhost, so nothing else needs to reach the port.
	DefaultHost = "127.0.0.1"
	// DefaultStaleAfter is how long the last frame stays usable. The Quest sends a
	// frame every 11-14 ms, so a gap this long means the app paused or the cable
	// was pulled, and held buttons must not stay held.
	DefaultStaleAfter = 200 * time.Millisecond
)

// HandState is one controller's state as sent by the Quest app: raw OpenXR
// values, meters, Y up.
type HandState struct {
	Tracked bool       `json:"tracked"`
	Pos     [3]float64 `json:"pos"`
	Quat    [4]float64 `json:"quat"` // x, y, z, w
	Trigger float64    `json:"trigger"`
	Grip    float64    `json:"grip"`
	Stick   [2]float64 `json:"stick"`
	AX      bool       `json:"ax"`
	BY      bool       `json:"by"`
	Menu    bool       `json:"menu"`
}

// Frame is one JSON line from the Quest app.
type Frame struct {
	TMs   int64     `json:"t_ms"`
	Left  HandState `json:"left"`
	Right HandState `json:"right"`
}

// Hand returns the state for "left" or "right".
func (f Frame) Hand(hand string) HandState {
	if hand == "left" {
		return f.Left
	}
	return f.Right
}

// ControllerStream listens for the Quest app and keeps its latest frame.
// One stream is shared by every component configured with the same address.
type ControllerStream struct {
	logger     logging.Logger
	listener   net.Listener
	staleAfter time.Duration
	cancel     context.CancelFunc
	workers    sync.WaitGroup

	mu          sync.Mutex
	conn        net.Conn
	latest      Frame
	receivedAt  time.Time
	frames      uint64
	stale       bool
	subscribers map[int]func(Frame)
	nextSubID   int

	bridge    *adbBridge        // nil when the adb bridge is turned off
	keepAwake *headsetKeepAwake // nil unless keep_headset_awake_while_in_use is set
}

// NewControllerStream starts listening on addr ("host:port").
func NewControllerStream(addr string, staleAfter time.Duration, logger logging.Logger) (*ControllerStream, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listening for the Quest app on %s: %w", addr, err)
	}
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &ControllerStream{
		logger:      logger,
		listener:    listener,
		staleAfter:  staleAfter,
		cancel:      cancel,
		stale:       true,
		subscribers: map[int]func(Frame){},
	}
	s.workers.Add(2)
	go s.acceptLoop(ctx)
	go s.staleWatchdog(ctx)
	logger.Infof("listening for the Quest app on %s", listener.Addr())
	return s, nil
}

// Addr is the address the stream is listening on.
func (s *ControllerStream) Addr() net.Addr { return s.listener.Addr() }

// Latest returns the most recent frame and whether it is fresh. A stale frame
// must be treated as "nothing tracked, nothing pressed".
func (s *ControllerStream) Latest() (Frame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.receivedAt.IsZero() || time.Since(s.receivedAt) > s.staleAfter {
		return Frame{}, false
	}
	return s.latest, true
}

// Subscribe calls fn for every frame received, and once with an empty frame when
// the stream goes stale, so held buttons are released. Call the returned function
// to unsubscribe.
func (s *ControllerStream) Subscribe(fn func(Frame)) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.nextSubID
	s.nextSubID++
	s.subscribers[id] = fn
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.subscribers, id)
	}
}

// Status describes the connection for DoCommand and Status calls.
func (s *ControllerStream) Status() map[string]interface{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := map[string]interface{}{
		"listening_on":    s.listener.Addr().String(),
		"connected":       s.conn != nil,
		"receiving":       !s.stale,
		"frames_received": float64(s.frames),
	}
	if !s.receivedAt.IsZero() {
		status["last_frame_age_ms"] = float64(time.Since(s.receivedAt).Milliseconds())
	}
	if !s.stale {
		status["left_tracked"] = s.latest.Left.Tracked
		status["right_tracked"] = s.latest.Right.Tracked
	}
	if s.bridge != nil {
		status["adb_bridge"] = s.bridge.status()
	} else {
		status["adb_bridge"] = "off"
	}
	if s.keepAwake != nil {
		status["headset_keep_awake"] = s.keepAwake.status()
	} else {
		status["headset_keep_awake"] = headsetKeepAwakeOff
	}
	return status
}

// HeadsetCommand runs the "wake_headset" and "sleep_headset" commands. It
// reports false when the command is not one of those.
func (s *ControllerStream) HeadsetCommand(ctx context.Context, command interface{}) (bool, error) {
	if command != "wake_headset" && command != "sleep_headset" {
		return false, nil
	}
	if s.keepAwake == nil {
		return true, fmt.Errorf("%v needs \"keep_headset_awake_while_in_use\": true on the Quest components", command)
	}
	if command == "wake_headset" {
		return true, s.keepAwake.wake(ctx)
	}
	return true, s.keepAwake.sleep(ctx)
}

// Close stops listening and drops the connection.
func (s *ControllerStream) Close() {
	if s.keepAwake != nil {
		s.keepAwake.close()
	}
	if s.bridge != nil {
		s.bridge.close()
	}
	s.cancel()
	_ = s.listener.Close()
	s.mu.Lock()
	if s.conn != nil {
		_ = s.conn.Close()
	}
	s.mu.Unlock()
	s.workers.Wait()
}

func (s *ControllerStream) acceptLoop(ctx context.Context) {
	defer s.workers.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() == nil {
				s.logger.Errorf("accepting the Quest app's connection: %v", err)
			}
			return
		}
		// The app reconnects after a pause or a replugged cable, so the newest
		// connection replaces any old one.
		s.mu.Lock()
		if s.conn != nil {
			_ = s.conn.Close()
		}
		s.conn = conn
		s.mu.Unlock()
		s.logger.Infof("Quest app connected from %s", conn.RemoteAddr())

		s.workers.Add(1)
		go s.readLoop(ctx, conn)
	}
}

func (s *ControllerStream) readLoop(ctx context.Context, conn net.Conn) {
	defer s.workers.Done()
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		var frame Frame
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			s.logger.Warnf("ignoring a line from the Quest app that is not valid JSON: %v", err)
			continue
		}
		s.mu.Lock()
		s.latest = frame
		s.receivedAt = time.Now()
		s.frames++
		s.stale = false
		subscribers := s.subscriberList()
		s.mu.Unlock()
		for _, fn := range subscribers {
			fn(frame)
		}
	}
	s.mu.Lock()
	if s.conn == conn {
		s.conn = nil
	}
	s.mu.Unlock()
	_ = conn.Close()
	if ctx.Err() == nil {
		s.logger.Infof("Quest app disconnected")
	}
}

// staleWatchdog tells subscribers once when frames stop arriving.
func (s *ControllerStream) staleWatchdog(ctx context.Context) {
	defer s.workers.Done()
	ticker := time.NewTicker(s.staleAfter / 4)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.mu.Lock()
		wentStale := !s.stale && time.Since(s.receivedAt) > s.staleAfter
		var subscribers []func(Frame)
		if wentStale {
			s.stale = true
			subscribers = s.subscriberList()
		}
		s.mu.Unlock()
		if wentStale {
			s.logger.Warnf("no data from the Quest app for %s; treating controllers as untracked and released", s.staleAfter)
			for _, fn := range subscribers {
				fn(Frame{})
			}
		}
	}
}

func (s *ControllerStream) subscriberList() []func(Frame) {
	list := make([]func(Frame), 0, len(s.subscribers))
	for _, fn := range s.subscribers {
		list = append(list, fn)
	}
	return list
}

// Components configured with the same address share one stream.
var (
	sharedStreamsMu sync.Mutex
	sharedStreams   = map[string]*sharedStream{}
)

type sharedStream struct {
	stream *ControllerStream
	users  int
}

// acquireSharedStream returns the stream for the config's address, starting it
// (and its adb bridge) if needed. The first component to ask decides the settings.
func acquireSharedStream(conf StreamConfig, logger logging.Logger) (*ControllerStream, error) {
	addr := conf.addr()
	sharedStreamsMu.Lock()
	defer sharedStreamsMu.Unlock()
	if shared, ok := sharedStreams[addr]; ok {
		shared.users++
		return shared.stream, nil
	}
	stream, err := NewControllerStream(addr, conf.staleAfter(), logger)
	if err != nil {
		return nil, err
	}
	if conf.adbBridgeEnabled() {
		_, hostPort, _ := net.SplitHostPort(stream.Addr().String())
		receiving := func() bool { _, fresh := stream.Latest(); return fresh }
		stream.bridge = newAdbBridge(newAdbRunner(conf.AdbPath), hostPort, receiving, logger)
		stream.bridge.start()
	}
	if conf.KeepHeadsetAwakeWhileInUse {
		idleAfter := time.Duration(conf.HeadsetSleepAfterIdleMinutes * float64(time.Minute))
		stream.keepAwake = newHeadsetKeepAwake(newAdbRunner(conf.AdbPath), idleAfter, logger)
		stream.Subscribe(stream.keepAwake.observe)
		stream.keepAwake.start()
	}
	sharedStreams[addr] = &sharedStream{stream: stream, users: 1}
	return stream, nil
}

// releaseSharedStream closes the stream for addr once nothing uses it.
func releaseSharedStream(addr string) {
	sharedStreamsMu.Lock()
	shared, ok := sharedStreams[addr]
	if ok {
		shared.users--
		if shared.users > 0 {
			ok = false
		} else {
			delete(sharedStreams, addr)
		}
	}
	sharedStreamsMu.Unlock()
	if ok {
		shared.stream.Close()
	}
}

// StreamConfig is the connection part of every component's attributes.
type StreamConfig struct {
	Host         string `json:"host,omitempty"`
	Port         int    `json:"port,omitempty"`
	StaleAfterMs int    `json:"stale_after_ms,omitempty"`
	// AdbBridge keeps `adb reverse` set up and starts the Quest app. Defaults to true.
	AdbBridge *bool `json:"adb_bridge,omitempty"`
	// AdbPath is where adb is, when it is not on the PATH or in a usual location.
	AdbPath string `json:"adb_path,omitempty"`
	// KeepHeadsetAwakeWhileInUse makes the headset behave as if it is being worn
	// while the controllers are in use, so it can sit on a desk. Needs adb.
	KeepHeadsetAwakeWhileInUse bool `json:"keep_headset_awake_while_in_use,omitempty"`
	// HeadsetSleepAfterIdleMinutes is how long the controllers can be idle before
	// the headset is allowed to sleep again. Defaults to 5.
	HeadsetSleepAfterIdleMinutes float64 `json:"headset_sleep_after_idle_minutes,omitempty"`
}

func (c StreamConfig) adbBridgeEnabled() bool { return c.AdbBridge == nil || *c.AdbBridge }

func (c StreamConfig) validate(path string) error {
	if c.Port < 0 || c.Port > 65535 {
		return fmt.Errorf("%s: port must be between 1 and 65535", path)
	}
	if c.StaleAfterMs < 0 {
		return fmt.Errorf("%s: stale_after_ms cannot be negative", path)
	}
	if c.HeadsetSleepAfterIdleMinutes < 0 {
		return fmt.Errorf("%s: headset_sleep_after_idle_minutes cannot be negative", path)
	}
	return nil
}

func (c StreamConfig) addr() string {
	host, port := c.Host, c.Port
	if host == "" {
		host = DefaultHost
	}
	if port == 0 {
		port = DefaultPort
	}
	return net.JoinHostPort(host, fmt.Sprint(port))
}

func (c StreamConfig) staleAfter() time.Duration {
	if c.StaleAfterMs == 0 {
		return DefaultStaleAfter
	}
	return time.Duration(c.StaleAfterMs) * time.Millisecond
}
