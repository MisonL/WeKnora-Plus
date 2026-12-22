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
const deploymentShapeEnv = "WEKNORA_DEPLOYMENT_SHAPE"

// DeploymentShape reports how this process is deployed, from the
// environment it runs in: a Kubernetes pod, a plain container, or the
// host process (Lite / desktop).
func DeploymentShape() string {
	// Only the shapes this package defines are accepted as an override;
	// anything else falls through to the probes so a stray env var cannot
	// relabel the deployment in /system/components.
	switch override := strings.ToLower(strings.TrimSpace(os.Getenv(deploymentShapeEnv))); override {
	case ShapeProcess, ShapeDocker, ShapeKubernetes:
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
