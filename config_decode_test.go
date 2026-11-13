package questviammodule

import (
	"testing"

	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/utils"
)

// The attributes arrive from viam-server as a map and are decoded by RDK, not by
// encoding/json, so embedded config structs must be flattened explicitly.
func TestAttributesDecodeIntoEmbeddedConfigs(t *testing.T) {
	attributes := utils.AttributeMap{
		"hand": "right", "port": 9100, "stale_after_ms": 150,
		"teleop_service": "teleop-clutch", "teleop_pair": "main",
		"gripper": "right-gripper", "gripper_mode": "command",
		"gripper_command": map[string]interface{}{"set": "$steps"}, "gripper_range": 255, "gripper_invert": true,
		"gripper_requires_grip": false,
	}
	conf, err := resource.TransformAttributeMap[*ControllerInputConfig](attributes)
	if err != nil {
		t.Fatal(err)
	}
	if conf.Hand != "right" || conf.Port != 9100 || conf.StaleAfterMs != 150 {
		t.Errorf("stream attributes not decoded: %+v", conf)
	}
	if conf.TeleopService != "teleop-clutch" || conf.TeleopPair != "main" || conf.Gripper != "right-gripper" ||
		conf.GripperMode != "command" || conf.GripperRange != 255 || !conf.GripperInvert || conf.GripperCommand["set"] != "$steps" {
		t.Errorf("link attributes not decoded: %+v", conf.TeleopLinkConfig)
	}
	if conf.gripperRequiresGrip() {
		t.Error("gripper_requires_grip: false was not decoded")
	}
	if !(TeleopLinkConfig{}).gripperRequiresGrip() {
		t.Error("the gripper should require the grip by default")
	}

	tracker, err := resource.TransformAttributeMap[*ControllerPoseTrackerConfig](utils.AttributeMap{"port": 9100, "host": "0.0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if tracker.Port != 9100 || tracker.Host != "0.0.0.0" {
		t.Errorf("pose tracker attributes not decoded: %+v", tracker)
	}
}
