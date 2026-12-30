package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"weave-os/router/internal/router/catalog"
)

func TestCatalogImageCheck(t *testing.T) {
	previous := catalog.Models
	t.Cleanup(func() { catalog.Models = previous })
	catalog.Models = []catalog.Model{
		{ID: "demo/text", ImageInput: catalog.ImageInputUnsupported, Providers: []catalog.ProviderBinding{{Provider: "one"}}},
		{ID: "demo/mixed", Providers: []catalog.ProviderBinding{{Provider: "one", MaxImagesPerRequest: 1}, {Provider: "two", MaxImagesPerRequest: 2}}},
		{ID: "demo/unknown", Providers: []catalog.ProviderBinding{{Provider: "three"}}},
	}
	path := filepath.Join(t.TempDir(), "catalog.json")
	check := func(count string) []byte {
		t.Helper()
		require.NoError(t, run([]string{"--catalog-json", path, "--check-images", count}, envLookup(nil), &bytes.Buffer{}, &bytes.Buffer{}))
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return data
	}
	var snapshot struct {
		Check struct {
			Count      int `json:"image_count"`
			Blocked    int `json:"blocked_models"`
			Unverified int `json:"unverified_models"`
		} `json:"image_check"`
		Models []struct {
			ID       string `json:"id"`
			Image    string `json:"image_input"`
			Bindings []struct {
				Limit  int    `json:"max_images_per_request"`
				Result string `json:"image_check"`
			} `json:"bindings"`
		} `json:"models"`
	}
	data := check("2")
	require.Equal(t, data, check("2"))
	require.NoError(t, json.Unmarshal(data, &snapshot))
	require.Equal(t, 2, snapshot.Check.Count)
	require.Equal(t, 1, snapshot.Check.Blocked)
	require.Equal(t, 2, snapshot.Check.Unverified)
	require.Len(t, snapshot.Models, 3)
	mixed, textOnly, unknown := snapshot.Models[0], snapshot.Models[1], snapshot.Models[2]
	require.Equal(t, "demo/mixed", mixed.ID)
	require.Equal(t, "unknown", mixed.Image)
	require.Equal(t, 1, mixed.Bindings[0].Limit)
	require.Equal(t, "over_limit", mixed.Bindings[0].Result)
	require.Equal(t, "unverified", mixed.Bindings[1].Result)
	require.Equal(t, "unsupported", textOnly.Image)
	require.Equal(t, "unsupported", textOnly.Bindings[0].Result)
	require.Equal(t, "unverified", unknown.Bindings[0].Result)
	require.NoError(t, json.Unmarshal(check("3"), &snapshot))
	require.Equal(t, 2, snapshot.Check.Blocked)
	require.Equal(t, 1, snapshot.Check.Unverified)
	require.NoError(t, run([]string{"--catalog-json", path}, envLookup(nil), &bytes.Buffer{}, &bytes.Buffer{}))
	plain, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(plain), "image_check")
	require.NotContains(t, string(plain), "image_input")
}

func TestCatalogImageCheckRequiresPositiveCountAndOfflineExport(t *testing.T) {
	for _, args := range [][]string{{"--check-images", "1"}, {"--catalog-json", filepath.Join(t.TempDir(), "ignored"), "--check-images", "0"}, {"--check-images", "-1"}} {
		require.ErrorContains(t, run(args, envLookup(nil), &bytes.Buffer{}, &bytes.Buffer{}), "--check-images")
	}
}
