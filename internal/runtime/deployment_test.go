package runtime

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDeploymentShape(t *testing.T) {
	env := deploymentShapeEnv
	t.Cleanup(func() { _ = os.Unsetenv(env) })

	// Explicit override wins over everything else.
	t.Setenv(env, "kubernetes")
	require.Equal(t, ShapeKubernetes, DeploymentShape())

	// An empty override falls through to the environment probes.
	t.Setenv(env, "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	require.Equal(t, ShapeKubernetes, DeploymentShape())

	// Arbitrary values are not deployment shapes; ignore them instead of
	// echoing them back through the API.
	t.Setenv(env, "bare-metal")
	require.Equal(t, ShapeKubernetes, DeploymentShape())

	// Without the Kubernetes marker the answer depends on the machine:
	// / .dockerenv exists in containerized test runners.
	_ = os.Unsetenv("KUBERNETES_SERVICE_HOST")
	require.Contains(t, []string{ShapeDocker, ShapeProcess}, DeploymentShape())
}
