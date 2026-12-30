package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/myml/linglong-tools/v2/internal/testuab"
	"github.com/stretchr/testify/require"
)

func TestInitExtractCmd(t *testing.T) {
	cmd := initExtractCmd()
	require.Equal(t, "extract", cmd.Use)
	for _, name := range []string{"file", "output", "dir"} {
		require.NotNil(t, cmd.Flags().Lookup(name), "missing flag %s", name)
	}
}

func TestExtractRunUABOutput(t *testing.T) {
	dir := t.TempDir()
	bundleContent := []byte("bundle-content")
	bundle := filepath.Join(dir, "bundle.squashfs")
	require.NoError(t, os.WriteFile(bundle, bundleContent, 0o644))

	uabPath, err := testuab.GenerateMinimalUAB(dir, bundle)
	require.NoError(t, err)

	output := filepath.Join(dir, "out.bin")
	require.NoError(t, extractRun(ExtractArgs{File: uabPath, OutputFile: output}))
	got, err := os.ReadFile(output)
	require.NoError(t, err)
	require.Equal(t, bundleContent, got)

	err = extractRun(ExtractArgs{
		File:       uabPath,
		OutputFile: filepath.Join(dir, "missing", "out.bin"),
	})
	require.ErrorContains(t, err, "save bundle file")
}
