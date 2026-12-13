package types

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The legacy web-search-config KV still accepts an API key and a proxy URL
// (which may embed credentials), and both are returned through the redacting
// response path — so they are secrets by contract and must not sit in the
// jsonb column as plaintext.
func TestWebSearchConfigValueEncryptsLegacySecrets(t *testing.T) {
	withAESKey(t, testAESKey32)
	cfg := WebSearchConfig{
		APIKey:     "websearch-key-plain",
		ProxyURL:   "http://user:pass@proxy.example:8080",
		MaxResults: 10,
	}

	raw, err := cfg.Value()
	require.NoError(t, err)
	encoded := string(raw.([]byte))

	assert.NotContains(t, encoded, "websearch-key-plain")
	assert.NotContains(t, encoded, "user:pass")
	assert.Contains(t, encoded, "enc:v1:")

	// The in-memory value used by the application must stay plaintext.
	assert.Equal(t, "websearch-key-plain", cfg.APIKey)
	assert.Equal(t, "http://user:pass@proxy.example:8080", cfg.ProxyURL)

	var loaded WebSearchConfig
	require.NoError(t, loaded.Scan(raw.([]byte)))
	assert.Equal(t, "websearch-key-plain", loaded.APIKey)
	assert.Equal(t, "http://user:pass@proxy.example:8080", loaded.ProxyURL)
	assert.Equal(t, 10, loaded.MaxResults)
}

func TestWebSearchConfigScanAcceptsLegacyPlaintext(t *testing.T) {
	withAESKey(t, testAESKey32)
	legacy := []byte(`{"api_key":"plain-key","proxy_url":"http://proxy.example","max_results":5}`)

	var cfg WebSearchConfig
	require.NoError(t, cfg.Scan(legacy))
	assert.Equal(t, "plain-key", cfg.APIKey)
	assert.Equal(t, "http://proxy.example", cfg.ProxyURL)
	assert.Equal(t, 5, cfg.MaxResults)
}

// Writes must round-trip through the preserved ciphertext: a row whose key was
// rotated keeps the original ciphertext on save instead of blanking it.
func TestWebSearchConfigPreservesUndecryptableCiphertext(t *testing.T) {
	withAESKey(t, testAESKey32)
	raw, err := (WebSearchConfig{APIKey: "lost-key"}).Value()
	require.NoError(t, err)

	// A different key makes the stored ciphertext unreadable.
	withAESKey(t, "fedcba9876543210fedcba9876543210")
	var loaded WebSearchConfig
	require.NoError(t, loaded.Scan(raw.([]byte)))
	assert.Empty(t, loaded.APIKey, "an undecryptable credential loads as empty")

	saved, err := loaded.Value()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(saved.([]byte)), `{`))
	var roundTripped map[string]interface{}
	require.NoError(t, json.Unmarshal(saved.([]byte), &roundTripped))
	apiKey, _ := roundTripped["api_key"].(string)
	assert.True(t, strings.HasPrefix(apiKey, "enc:v1:"),
		"the original ciphertext must be written back instead of blanked")
}
