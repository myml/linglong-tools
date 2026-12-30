package uab

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/myml/linglong-tools/v2/internal/testuab"
	"github.com/myml/linglong-tools/v2/pkg/types"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

const (
	letterBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	// testMetaDigest 是 testMetaJson 中的占位 digest，生成时会替换为真实 bundle 的 sha256。
	testMetaDigest = testuab.TestMetaDigest
	testMetaJson   = testuab.TestMetaJSON
)

type UABTestSuite struct {
	TmpUAB string
	suite.Suite
}

func genData(size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = letterBytes[rand.Intn(len(letterBytes))]
	}
	return b
}

func generateMinimalUAB(root string, bundle string) (string, error) {
	return testuab.GenerateMinimalUAB(root, bundle)
}

func generateUABWithMeta(root string, bundle string, metaTemplate string) (string, error) {
	return testuab.GenerateWithMeta(root, bundle, metaTemplate)
}

func generateMinimalBundle(root string) (string, error) {
	bundleDir := filepath.Join(root, "bundle")
	err := os.MkdirAll(bundleDir, 0o755)
	if err != nil {
		return "", fmt.Errorf("failed to create directory %s: %w", bundleDir, err)
	}

	// binary
	data := genData(1024 * 1024)
	binPath := filepath.Join(bundleDir, "fake-loader")
	err = os.WriteFile(binPath, data, 0o644)
	if err != nil {
		return "", fmt.Errorf("failed to create binary %s: %w", binPath, err)
	}

	// sub directory
	extraDir := filepath.Join(bundleDir, "subDir")
	err = os.MkdirAll(extraDir, 0o755)
	if err != nil {
		return "", fmt.Errorf("failed to create directory %s: %w", extraDir, err)
	}

	// symlink
	symName := filepath.Join(bundleDir, "subDir-symlink")
	err = os.Symlink("extra", symName)
	if err != nil {
		return "", fmt.Errorf("failed to create symlink %s: %w", symName, err)
	}

	// regular file in subDir
	for i := 0; i < 10; i++ {
		tmpData := genData(1024 * 256)
		tmpName := "test-file-" + string(tmpData[:4]) + ".txt"
		tmpFile := filepath.Join(extraDir, tmpName)
		err = os.WriteFile(tmpFile, data, 0o644)
		if err != nil {
			return "", fmt.Errorf("failed to writeFile %s: %w", tmpFile, err)
		}

		if i%2 == 0 {
			symName := filepath.Join(extraDir, "sym-"+tmpName)
			err = os.Symlink(tmpFile, symName)
			if err != nil {
				return "", fmt.Errorf("failed to create symlink %s: %w", symName, err)
			}
		}
	}

	bundleFile := filepath.Join(root, "bundle.ef")
	cmd := exec.Command("mkfs.erofs", "-zlz4hc,9", "-b4096", bundleFile, bundleDir)
	err = cmd.Run()
	if err != nil {
		return "", fmt.Errorf("failed make erofs image: %w", err)
	}

	return bundleFile, nil
}

func TestAppInfo(t *testing.T) {
	runtimeLayer := types.UABLayerInfo{Info: types.LayerInfo{
		ID:     "org.deepin.runtime",
		Kind:   "runtime",
		Module: "binary",
	}}
	appLayer := types.UABLayerInfo{Info: types.LayerInfo{
		ID:     "org.deepin.app",
		Kind:   "app",
		Module: "binary",
	}}
	baseLayer := types.UABLayerInfo{Info: types.LayerInfo{
		ID:     "org.deepin.base",
		Kind:   "base",
		Module: "binary",
	}}

	t.Run("prefers app layer", func(t *testing.T) {
		u := &UAB{metadata: types.UABFileMetaInfo{
			Layers: []types.UABLayerInfo{runtimeLayer, appLayer},
		}}

		info, err := u.AppInfo()
		require.NoError(t, err)
		require.Equal(t, appLayer.Info, info)

		path, err := u.AppLayerPath()
		require.NoError(t, err)
		require.Equal(t, filepath.Join("layers", "org.deepin.app", "binary"), path)
	})

	t.Run("uses sole runtime layer", func(t *testing.T) {
		u := &UAB{metadata: types.UABFileMetaInfo{
			Layers: []types.UABLayerInfo{runtimeLayer},
		}}

		info, err := u.AppInfo()
		require.NoError(t, err)
		require.Equal(t, runtimeLayer.Info, info)

		path, err := u.AppLayerPath()
		require.NoError(t, err)
		require.Equal(t, filepath.Join("layers", "org.deepin.runtime", "binary"), path)
	})

	t.Run("rejects multiple layers without app", func(t *testing.T) {
		u := &UAB{metadata: types.UABFileMetaInfo{
			Layers: []types.UABLayerInfo{baseLayer, runtimeLayer},
		}}

		_, err := u.AppInfo()
		require.Error(t, err)

		path, err := u.AppLayerPath()
		require.Error(t, err)
		require.Empty(t, path)
	})

	t.Run("rejects bundle without app or runtime layer", func(t *testing.T) {
		u := &UAB{metadata: types.UABFileMetaInfo{
			Layers: []types.UABLayerInfo{baseLayer},
		}}

		_, err := u.AppInfo()
		require.Error(t, err)

		path, err := u.AppLayerPath()
		require.Error(t, err)
		require.Empty(t, path)
	})
}

func (suite *UABTestSuite) TestExtract() {
	assert := suite.Require()

	uabFile, err := Open(suite.TmpUAB)
	assert.NoError(err)
	defer func() { _ = uabFile.Close() }()

	extractDir, err := os.MkdirTemp("", "test-extract-*")
	assert.NoError(err)
	defer func() { _ = os.RemoveAll(extractDir) }()

	err = uabFile.Extract(extractDir)
	assert.NoError(err)
}

func (suite *UABTestSuite) TestInsertSign() {
	assert := suite.Require()

	data, err := os.ReadFile(suite.TmpUAB)
	assert.NoError(err)
	signedUAB := filepath.Join(suite.T().TempDir(), "signed.uab")
	assert.NoError(os.WriteFile(signedUAB, data, 0o644))

	signDir := suite.T().TempDir()
	assert.NoError(os.WriteFile(filepath.Join(signDir, "hello.txt"), []byte("hello sign"), 0o644))

	u, err := Open(signedUAB)
	assert.NoError(err)
	defer func() { _ = u.Close() }()

	assert.False(u.HasSign())
	assert.Zero(u.SignSize())

	assert.NoError(u.InsertSign(signDir, false))
	assert.True(u.HasSign())
	assert.NotZero(u.SignSize())

	assert.Error(u.InsertSign(signDir, false))
	assert.NoError(u.InsertSign(signDir, true))

	extractDir := suite.T().TempDir()
	assert.NoError(u.ExtractSign(extractDir))
	content, err := os.ReadFile(filepath.Join(extractDir, "hello.txt"))
	assert.NoError(err)
	assert.Equal([]byte("hello sign"), content)

	// 这里的 bundle 是随机字节，不含 layers/ 层目录，完整性校验会拒绝解压。
	bundleDir := suite.T().TempDir()
	err = u.Extract(bundleDir)
	assert.ErrorContains(err, "layers")
}

func (suite *UABTestSuite) TestUpdateSignResize() {
	assert := suite.Require()

	data, err := os.ReadFile(suite.TmpUAB)
	assert.NoError(err)
	uabPath := filepath.Join(suite.T().TempDir(), "resize.uab")
	assert.NoError(os.WriteFile(uabPath, data, 0o644))

	bigDir := suite.T().TempDir()
	assert.NoError(os.WriteFile(filepath.Join(bigDir, "big.bin"), bytes.Repeat([]byte("x"), 64*1024), 0o644))
	smallDir := suite.T().TempDir()
	assert.NoError(os.WriteFile(filepath.Join(smallDir, "small.bin"), []byte("small"), 0o644))

	u, err := Open(uabPath)
	assert.NoError(err)
	defer func() { _ = u.Close() }()

	assert.NoError(u.InsertSign(bigDir, false))
	bigSign := u.SignSize()
	bigSize := fileSize(suite.T(), uabPath)
	shstrOffset := shstrtabOffset(suite.T(), uabPath)
	assert.NotZero(shstrOffset)

	assert.NoError(u.InsertSign(smallDir, true))
	assert.Less(u.SignSize(), bigSign)
	assert.Less(fileSize(suite.T(), uabPath), bigSize)
	assert.Equal(shstrOffset, shstrtabOffset(suite.T(), uabPath))

	assert.NoError(u.InsertSign(bigDir, true))
	assert.Equal(bigSign, u.SignSize())
	assert.Equal(bigSize, fileSize(suite.T(), uabPath))
	assert.Equal(shstrOffset, shstrtabOffset(suite.T(), uabPath))
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Size()
}

func shstrtabOffset(t *testing.T, path string) uint64 {
	t.Helper()
	ef, err := elf.Open(path)
	require.NoError(t, err)
	defer func() { _ = ef.Close() }()
	section := ef.Section(".shstrtab")
	require.NotNil(t, section)
	return section.Offset
}

func TestUABTestSuite(t *testing.T) {
	_, err := exec.LookPath("mkfs.erofs")
	if err != nil {
		t.Skip("mkfs.erofs not found")
	}

	temp, err := os.MkdirTemp("", "test-uabBundle-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %s", err.Error())
	}
	defer func() { _ = os.RemoveAll(temp) }()

	bundleFile, err := generateMinimalBundle(temp)
	if err != nil {
		t.Fatalf("failed to generate minimal bundle: %s", err.Error())
	}

	testUAB, err := generateMinimalUAB(temp, bundleFile)
	if err != nil {
		t.Fatalf("failed to generate minimal uab: %s", err.Error())
	}

	uabSuite := new(UABTestSuite)
	uabSuite.TmpUAB = testUAB

	suite.Run(t, uabSuite)
}

// sha256File 计算文件的 sha256 十六进制摘要。
func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}
