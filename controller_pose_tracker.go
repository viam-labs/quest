package questviammodule

import (
	"context"
	"fmt"

	"go.viam.com/rdk/components/posetracker"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/resource"
)

// ControllerPoseTrackerModel reports the Quest controllers' poses as the bodies
// "left" and "right".
var ControllerPoseTrackerModel = resource.NewModel("viam", "quest", "controller-pose-tracker")

// Body names returned by the pose tracker.
const (
	LeftBody  = "left"
	RightBody = "right"
)

func init() {
	resource.RegisterComponent(posetracker.API, ControllerPoseTrackerModel,
		resource.Registration[posetracker.PoseTracker, *ControllerPoseTrackerConfig]{
			Constructor: newControllerPoseTracker,
		})
}

// ControllerPoseTrackerConfig is the pose tracker's attributes.
type ControllerPoseTrackerConfig struct {
	// RDK decodes attributes with mapstructure, which only flattens embedded
	// structs when told to.
	StreamConfig `json:",squash"`
}

// Validate checks the attributes. The pose tracker depends on nothing.
func (c *ControllerPoseTrackerConfig) Validate(path string) ([]string, []string, error) {
	return nil, nil, c.StreamConfig.validate(path)
}

type controllerPoseTracker struct {
	resource.Named

	logger        logging.Logger
	stream        *ControllerStream
	releaseStream func()
}

func newControllerPoseTracker(
	_ context.Context, _ resource.Dependencies, rawConf resource.Config, logger logging.Logger,
) (posetracker.PoseTracker, error) {
	conf, err := resource.NativeConfig[*ControllerPoseTrackerConfig](rawConf)
	if err != nil {
		return nil, err
	}
	addr := conf.addr()
	stream, err := acquireSharedStream(conf.StreamConfig, logger)
	if err != nil {
		return nil, err
	}
	return newControllerPoseTrackerFromStream(rawConf.ResourceName(), stream, func() { releaseSharedStream(addr) }, logger), nil
}

func newControllerPoseTrackerFromStream(
	name resource.Name, stream *ControllerStream, releaseStream func(), logger logging.Logger,
) *controllerPoseTracker {
	return &controllerPoseTracker{
		Named:         name.AsNamed(),
		logger:        logger,
		stream:        stream,
		releaseStream: releaseStream,
	}
}

// Poses returns the pose of each tracked controller, in millimeters and Viam's
// axes, in this component's own frame. A controller that is not tracked, or any
// controller while the stream is stale, is left out of the map: consumers such as
// viam:teleop:clutch treat a missing body as "not tracked" and stop.
func (t *controllerPoseTracker) Poses(
	_ context.Context, bodyNames []string, _ map[string]interface{},
) (referenceframe.FrameSystemPoses, error) {
	if len(bodyNames) == 0 {
		bodyNames = []string{LeftBody, RightBody}
	}
	for _, body := range bodyNames {
		if body != LeftBody && body != RightBody {
			return nil, fmt.Errorf("unknown body %q: the Quest pose tracker reports %q and %q", body, LeftBody, RightBody)
		}
	}

	poses := referenceframe.FrameSystemPoses{}
	frame, fresh := t.stream.Latest()
	if !fresh {
		return poses, nil
	}
	for _, body := range bodyNames {
		hand := frame.Hand(body)
		if !hand.Tracked {
			continue
		}
		poses[body] = referenceframe.NewPoseInFrame(t.Name().ShortName(), openXRToViamPose(hand.Pos, hand.Quat))
	}
	return poses, nil
}

// DoCommand supports {"command": "status"}, and "wake_headset" and "sleep_headset"
// when keep_headset_awake_while_in_use is set.
func (t *controllerPoseTracker) DoCommand(ctx context.Context, cmd map[string]interface{}) (map[string]interface{}, error) {
	if cmd["command"] == "status" {
		return t.stream.Status(), nil
	}
	if handled, err := t.stream.HeadsetCommand(ctx, cmd["command"]); handled {
		if err != nil {
			return nil, err
		}
		return t.stream.Status(), nil
	}
	return nil, fmt.Errorf("unknown command %v: the commands are \"status\", \"wake_headset\" and \"sleep_headset\"", cmd["command"])
}

// Status reports the connection to the Quest app.
func (t *controllerPoseTracker) Status(context.Context) (map[string]interface{}, error) {
	return t.stream.Status(), nil
}

func (t *controllerPoseTracker) Close(context.Context) error {
	if t.releaseStream != nil {
		t.releaseStream()
		t.releaseStream = nil
	}
	return nil
}
