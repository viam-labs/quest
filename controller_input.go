package quest

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"go.viam.com/rdk/components/gripper"
	"go.viam.com/rdk/components/input"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/services/generic"
)

var ControllerInputModel = NamespaceFamily.WithModel("controller-input")

// How each Quest input appears as an input controller control.
const (
	ThumbstickXControl    = input.AbsoluteX   // thumbstick left/right, -1 to 1
	ThumbstickYControl    = input.AbsoluteY   // thumbstick down/up, -1 to 1
	TriggerControl        = input.AbsoluteZ   // index trigger, 0 to 1
	GripControl           = input.AbsoluteRZ  // side grip, 0 to 1
	GripPressedControl    = input.ButtonLT    // grip squeezed past the threshold
	TriggerPressedControl = input.ButtonRT    // trigger pulled past the threshold
	LowerFaceControl      = input.ButtonSouth // A on the right controller, X on the left
	UpperFaceControl      = input.ButtonNorth // B on the right controller, Y on the left
	MenuControl           = input.ButtonMenu  // menu button (left controller)
)

// A grip or trigger counts as pressed above pressThreshold and released below
// releaseThreshold. The gap stops a half-held squeeze from flickering.
const (
	pressThreshold   = 0.6
	releaseThreshold = 0.4
	// Axis changes smaller than this are not reported as events.
	axisDeadband = 0.01
)

var controllerInputControls = []input.Control{
	ThumbstickXControl, ThumbstickYControl, TriggerControl, GripControl,
	GripPressedControl, TriggerPressedControl, LowerFaceControl, UpperFaceControl, MenuControl,
}

func init() {
	resource.RegisterComponent(input.API, ControllerInputModel,
		resource.Registration[input.Controller, *ControllerInputConfig]{
			Constructor: newControllerInput,
		})
}

// ControllerInputConfig is the input controller's attributes.
type ControllerInputConfig struct {
	// RDK decodes attributes with mapstructure, which only flattens embedded
	// structs when told to.
	StreamConfig     `json:",squash"`
	TeleopLinkConfig `json:",squash"`
	// Hand is "left" or "right".
	Hand string `json:"hand"`
	// ButtonActions maps "south", "north" or "menu" to a switch position to set
	// when that button is pressed.
	ButtonActions map[string]ButtonAction `json:"button_actions,omitempty"`
}

// Validate checks the attributes. The input controller depends on the teleop
// service and gripper only when they are configured.
func (c *ControllerInputConfig) Validate(path string) ([]string, []string, error) {
	if c.Hand != LeftBody && c.Hand != RightBody {
		return nil, nil, fmt.Errorf("%s: hand must be %q or %q", path, LeftBody, RightBody)
	}
	if err := c.StreamConfig.validate(path); err != nil {
		return nil, nil, err
	}
	if err := c.TeleopLinkConfig.validate(path); err != nil {
		return nil, nil, err
	}
	actionDeps, err := validateButtonActions(path, c.ButtonActions)
	if err != nil {
		return nil, nil, err
	}
	return append(c.TeleopLinkConfig.dependencies(), actionDeps...), nil, nil
}

type controllerInput struct {
	resource.AlwaysRebuild

	name resource.Name

	logger        logging.Logger
	hand          string
	stream        *ControllerStream
	unsubscribe   func()
	releaseStream func()
	link          *teleopLink    // nil unless a teleop service or gripper is configured
	buttons       *buttonActions // nil unless button_actions is configured

	mu        sync.Mutex
	events    map[input.Control]input.Event
	callbacks map[input.Control]map[input.EventType][]input.ControlFunction
}

func newControllerInput(
	_ context.Context, deps resource.Dependencies, rawConf resource.Config, logger logging.Logger,
) (input.Controller, error) {
	conf, err := resource.NativeConfig[*ControllerInputConfig](rawConf)
	if err != nil {
		return nil, err
	}

	var bound []boundButtonAction
	for button, action := range conf.ButtonActions {
		target, err := toggleswitch.FromProvider(deps, action.Switch)
		if err != nil {
			return nil, fmt.Errorf("button_actions.%s: switch %q: %w", button, action.Switch, err)
		}
		bound = append(bound, boundButtonAction{button: button, switchName: action.Switch, position: action.Position, target: target})
	}

	var link *teleopLink
	if conf.TeleopLinkConfig.enabled() {
		var teleop commandable
		if conf.TeleopService != "" {
			service, err := generic.FromProvider(deps, conf.TeleopService)
			if err != nil {
				return nil, fmt.Errorf("teleop_service %q: %w", conf.TeleopService, err)
			}
			teleop = service
		}
		var grip grabber
		if conf.Gripper != "" {
			g, err := gripper.FromProvider(deps, conf.Gripper)
			if err != nil {
				return nil, fmt.Errorf("gripper %q: %w", conf.Gripper, err)
			}
			grip = g
		}
		link = newTeleopLink(conf.TeleopLinkConfig, conf.Hand, teleop, grip, logger)
	}

	addr := conf.addr()
	stream, err := acquireSharedStream(conf.StreamConfig, logger)
	if err != nil {
		if link != nil {
			link.close()
		}
		return nil, err
	}
	c := newControllerInputFromStream(rawConf.ResourceName(), conf.Hand, stream, func() { releaseSharedStream(addr) }, link, logger)
	if len(bound) > 0 {
		c.setButtonActions(newButtonActions(bound, link, logger))
	}
	return c, nil
}

func (c *controllerInput) setButtonActions(buttons *buttonActions) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buttons = buttons
}

func newControllerInputFromStream(
	name resource.Name, hand string, stream *ControllerStream, releaseStream func(), link *teleopLink, logger logging.Logger,
) *controllerInput {
	c := &controllerInput{
		name:          name,
		logger:        logger,
		hand:          hand,
		stream:        stream,
		releaseStream: releaseStream,
		link:          link,
		events:        map[input.Control]input.Event{},
		callbacks:     map[input.Control]map[input.EventType][]input.ControlFunction{},
	}
	now := time.Now()
	for _, control := range controllerInputControls {
		eventType := input.PositionChangeAbs
		if isButton(control) {
			eventType = input.ButtonRelease
		}
		c.events[control] = input.Event{Time: now, Event: eventType, Control: control, Value: 0}
	}
	c.unsubscribe = stream.Subscribe(c.handleFrame)
	return c
}

func (c *controllerInput) Name() resource.Name {
	return c.name
}

func isButton(control input.Control) bool {
	switch control {
	case GripPressedControl, TriggerPressedControl, LowerFaceControl, UpperFaceControl, MenuControl:
		return true
	default:
		return false
	}
}

// handleFrame turns one frame into events for whatever changed. A stale stream
// delivers an empty frame, which releases every button and zeroes every axis.
func (c *controllerInput) handleFrame(frame Frame) {
	hand := frame.Hand(c.hand)
	now := time.Now()

	type firing struct {
		fn    input.ControlFunction
		event input.Event
	}
	var firings []firing
	var presses []input.Control

	c.mu.Lock()
	update := func(event input.Event) {
		c.events[event.Control] = event
		byType := c.callbacks[event.Control]
		for _, fn := range byType[event.Event] {
			firings = append(firings, firing{fn, event})
		}
		if event.Event == input.ButtonPress || event.Event == input.ButtonRelease {
			for _, fn := range byType[input.ButtonChange] {
				firings = append(firings, firing{fn, event})
			}
		}
		for _, fn := range byType[input.AllEvents] {
			firings = append(firings, firing{fn, event})
		}
	}
	axis := func(control input.Control, value float64) {
		last := c.events[control].Value
		// Always report the return to exactly zero, so a released axis reads 0.
		if math.Abs(value-last) < axisDeadband && !(value == 0 && last != 0) {
			return
		}
		update(input.Event{Time: now, Event: input.PositionChangeAbs, Control: control, Value: value})
	}
	button := func(control input.Control, pressed bool) {
		wasPressed := c.events[control].Value == 1
		if pressed == wasPressed {
			return
		}
		event := input.Event{Time: now, Event: input.ButtonRelease, Control: control, Value: 0}
		if pressed {
			event.Event, event.Value = input.ButtonPress, 1
			if c.buttons != nil && c.buttons.handles(control) {
				presses = append(presses, control)
			}
		}
		update(event)
	}
	analogButton := func(control input.Control, value float64) {
		wasPressed := c.events[control].Value == 1
		button(control, value > pressThreshold || (wasPressed && value > releaseThreshold))
	}

	axis(ThumbstickXControl, hand.Stick[0])
	axis(ThumbstickYControl, hand.Stick[1])
	axis(TriggerControl, hand.Trigger)
	axis(GripControl, hand.Grip)
	analogButton(GripPressedControl, hand.Grip)
	analogButton(TriggerPressedControl, hand.Trigger)
	button(LowerFaceControl, hand.AX)
	button(UpperFaceControl, hand.BY)
	button(MenuControl, hand.Menu)
	gripHeld := c.events[GripPressedControl].Value == 1
	buttons := c.buttons
	c.mu.Unlock()

	for _, control := range presses {
		buttons.pressed(control, gripHeld)
	}

	if c.link != nil {
		c.link.updateWithTracking(gripHeld, hand.Trigger, hand.Tracked)
	}

	// Callbacks run outside the lock so they can call back into this controller.
	ctx := context.Background()
	for _, f := range firings {
		f.fn(ctx, f.event)
	}
}

func (c *controllerInput) Controls(context.Context, map[string]interface{}) ([]input.Control, error) {
	return append([]input.Control(nil), controllerInputControls...), nil
}

func (c *controllerInput) Events(context.Context, map[string]interface{}) (map[input.Control]input.Event, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	events := make(map[input.Control]input.Event, len(c.events))
	for control, event := range c.events {
		events[control] = event
	}
	return events, nil
}

func (c *controllerInput) RegisterControlCallback(
	_ context.Context, control input.Control, triggers []input.EventType, ctrlFunc input.ControlFunction, _ map[string]interface{},
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.events[control]; !ok {
		return fmt.Errorf("the Quest controller has no control %q", control)
	}
	if c.callbacks[control] == nil {
		c.callbacks[control] = map[input.EventType][]input.ControlFunction{}
	}
	for _, trigger := range triggers {
		if ctrlFunc == nil {
			delete(c.callbacks[control], trigger)
			continue
		}
		c.callbacks[control][trigger] = append(c.callbacks[control][trigger], ctrlFunc)
	}
	return nil
}

// DoCommand supports {"command": "status"}, and "wake_headset" and "sleep_headset"
// when keep_headset_awake_while_in_use is set.
func (c *controllerInput) DoCommand(ctx context.Context, cmd map[string]interface{}) (map[string]interface{}, error) {
	if cmd["command"] == "status" {
		return c.Status(ctx)
	}
	if handled, err := c.stream.HeadsetCommand(ctx, cmd["command"]); handled {
		if err != nil {
			return nil, err
		}
		return c.Status(ctx)
	}
	return nil, fmt.Errorf("unknown command %v: the commands are \"status\", \"wake_headset\" and \"sleep_headset\"", cmd["command"])
}

// Status reports the connection to the Quest app and, when configured, the
// teleop and gripper link.
func (c *controllerInput) Status(context.Context) (map[string]interface{}, error) {
	status := c.stream.Status()
	if c.link != nil {
		for key, value := range c.link.status() {
			status[key] = value
		}
	}
	c.mu.Lock()
	buttons := c.buttons
	c.mu.Unlock()
	if buttons != nil {
		for key, value := range buttons.status() {
			status[key] = value
		}
	}
	return status, nil
}

func (c *controllerInput) Close(context.Context) error {
	if c.unsubscribe != nil {
		c.unsubscribe()
		c.unsubscribe = nil
	}
	c.mu.Lock()
	buttons := c.buttons
	c.mu.Unlock()
	if buttons != nil {
		buttons.close()
	}
	if c.link != nil {
		c.link.close()
	}
	if c.releaseStream != nil {
		c.releaseStream()
		c.releaseStream = nil
	}
	return nil
}
