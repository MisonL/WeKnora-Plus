package file

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestOSSStagingComposeAllowsDirectECSRole(t *testing.T) {
	contents, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "deploy", "nora", "docker-compose.staging.example.yml"))
	require.NoError(t, err)
	var compose struct {
		Services struct {
			App struct {
				Environment []string `yaml:"environment"`
			} `yaml:"app"`
		} `yaml:"services"`
	}
	require.NoError(t, yaml.Unmarshal(contents, &compose))
	for _, name := range []string{"unset session parameters", "empty session parameters"} {
		t.Run(name, func(t *testing.T) {
			environment := map[string]string{
				"OSS_AUTH_TYPE": "ecs_ram_role", "OSS_ENDPOINT": "oss-cn-hangzhou.aliyuncs.com",
				"OSS_REGION": "cn-hangzhou", "OSS_BUCKET_NAME": "bucket",
			}
			if name == "empty session parameters" {
				environment["OSS_ROLE_SESSION_NAME"] = ""
				environment["OSS_ROLE_SESSION_EXPIRATION"] = ""
			}
			values := make(map[string]string)
			for _, entry := range compose.Services.App.Environment {
				key, value, ok := strings.Cut(entry, "=")
				require.True(t, ok)
				// The overlay uses Compose's ${NAME:-default} substitutions.
				values[key] = os.Expand(value, func(expression string) string {
					variable, fallback, _ := strings.Cut(expression, ":-")
					if environment[variable] != "" {
						return environment[variable]
					}
					return fallback
				})
			}
			var expiration int
			if values["OSS_ROLE_SESSION_EXPIRATION"] != "" {
				expiration, err = strconv.Atoi(values["OSS_ROLE_SESSION_EXPIRATION"])
				require.NoError(t, err)
			}
			require.NoError(t, validateOSSAuthConfig(OSSAuthConfig{
				Endpoint: values["OSS_ENDPOINT"], Region: values["OSS_REGION"], BucketName: values["OSS_BUCKET_NAME"],
				AccessKey: values["OSS_ACCESS_KEY"], SecretKey: values["OSS_SECRET_KEY"],
				AuthType: values["OSS_AUTH_TYPE"], RoleARN: values["OSS_ROLE_ARN"],
				SessionName: values["OSS_ROLE_SESSION_NAME"], Expiration: expiration,
				STSEndpoint: values["OSS_STS_ENDPOINT"], Policy: values["OSS_POLICY"], ExternalID: values["OSS_EXTERNAL_ID"],
			}))
		})
	}
}
