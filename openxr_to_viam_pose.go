package questviammodule

import (
	"github.com/golang/geo/r3"
	"go.viam.com/rdk/spatialmath"
)

// openXRToViamPose converts a controller pose from the Quest's OpenXR frame to
// Viam's conventions.
//
//	OpenXR: metres,      X right,   Y up,   Z towards the user (forward is -Z)
//	Viam:   millimetres, X forward, Y left, Z up
//
// Both are right-handed, so this is a pure relabelling of axes:
//
//	viam X = -openxr Z,  viam Y = -openxr X,  viam Z = openxr Y
//
// The same relabelling applies to the rotation, so a controller pointing forward
// with its top up has the identity orientation in both.
func openXRToViamPose(pos [3]float64, quatXYZW [4]float64) spatialmath.Pose {
	const metresToMillimetres = 1000.0
	point := r3.Vector{
		X: -pos[2] * metresToMillimetres,
		Y: -pos[0] * metresToMillimetres,
		Z: pos[1] * metresToMillimetres,
	}
	qx, qy, qz, qw := quatXYZW[0], quatXYZW[1], quatXYZW[2], quatXYZW[3]
	if qx == 0 && qy == 0 && qz == 0 && qw == 0 {
		qw = 1
	}
	orientation := &spatialmath.Quaternion{Real: qw, Imag: -qz, Jmag: -qx, Kmag: qy}
	return spatialmath.NewPose(point, orientation)
}
