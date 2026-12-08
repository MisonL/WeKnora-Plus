package runtime

import (
	"os"
	"strings"
)

// Deployment shapes reported by DeploymentShape.
const (
	ShapeProcess    = "process"
	ShapeDocker     = "docker"
	ShapeKubernetes = "kubernetes"
)

// deploymentShapeEnv lets tests force a shape; production code never sets it.
var deploymentShapeEnv = "WEKNORA_DEPLOYMENT_SHAPE"

// DeploymentShape reports how this process is deployed, from the
// environment it runs in: a Kubernetes pod, a plain container, or the
// host process (Lite / desktop).
func DeploymentShape() string {
	if override := strings.ToLower(strings.TrimSpace(os.Getenv(deploymentShapeEnv))); override != "" {
		return override
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return ShapeKubernetes
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return ShapeDocker
	}
	return ShapeProcess
}
