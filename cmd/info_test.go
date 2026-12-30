package cmd

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"io/ioutil"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/myml/linglong-tools/v2/internal/testuab"
	"github.com/myml/linglong-tools/v2/pkg/types"
	"github.com/stretchr/testify/require"
)

func init() {
	log.SetFlags(log.Lshortfile | log.LstdFlags)
}

// 生成一个临时layer文件用于测试
func genLayerFile(assert *require.Assertions, info types.LayerFileMetaInfo) string {
	// 写入头部标识
	var buff bytes.Buffer
	buff.WriteString(info.Head)
	buff.Write(bytes.Repeat([]byte{0}, 40))
	buff.Truncate(40)

	payload, err := json.Marshal(info)
	assert.NoError(err)
	// 写入payload size
	err = binary.Write(&buff, binary.LittleEndian, uint32(len(payload)))
	assert.NoError(err)
	// 写入payload
	_, err = buff.Write(payload)
	assert.NoError(err)
	// 写入erofs内容
	_, err = buff.WriteString("erofs image content")
	assert.NoError(err)
	// 创建临时文件
	f, err := ioutil.TempFile("", "test-*.layer") // for go 1.15
	assert.NoError(err)
	defer f.Close()
	// 将缓存区写入临时文件中
	_, err = f.Write(buff.Bytes())
	assert.NoError(err)
	err = f.Close()
	assert.NoError(err)
	return f.Name()
}

func TestInfoRun(t *testing.T) {
	assert := require.New(t)
	head := "<<< linglong >>>"
	appID := "test"
	// 生成文件
	var metaInfo types.LayerFileMetaInfo
	metaInfo.Head = head
	metaInfo.Info.Appid = appID
	metaInfo.Info.Arch = append(metaInfo.Info.Arch, "amd64")
	fname := genLayerFile(assert, metaInfo)
	defer os.Remove(fname)
	assert.NotEmpty(fname)
	var infoArgs InfoArgs
	// 测试file参数
	infoArgs.InputFile = fname
	assert.NoError(InfoRun(infoArgs))
	// 测试prettier参数
	infoArgs.PrettierOutput = true
	assert.NoError(InfoRun(infoArgs))
	// 测试format参数
	infoArgs.FormatOutput = "{{ .Raw }}"
	assert.NoError(InfoRun(infoArgs))
	infoArgs.FormatOutput = "{{ index .Info.Arch 0 }}"
	assert.NoError(InfoRun(infoArgs))
	// 测试format数组越界
	infoArgs.FormatOutput = "{{ index .Info.Arch 1 }}"
	assert.Error(InfoRun(infoArgs))
}

func generateInfoUAB(t *testing.T, format string) string {
	t.Helper()

	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.img")
	require.NoError(t, os.WriteFile(bundle, []byte("bundle"), 0o644))

	meta := testuab.TestMetaJSON
	if format != "" {
		meta = testuab.MetaJSONWithBundleFormat(format)
	}

	uabPath, err := testuab.GenerateWithMeta(dir, bundle, meta)
	require.NoError(t, err)
	return uabPath
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()

	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)

	os.Stdout = w
	fnErr := fn()
	closeErr := w.Close()
	os.Stdout = old

	out, readErr := io.ReadAll(r)
	require.NoError(t, readErr)
	require.NoError(t, closeErr)
	require.NoError(t, r.Close())

	return string(out), fnErr
}

func TestUABInfoBundleFormat(t *testing.T) {
	cases := []struct {
		name      string
		format    string
		want      string
		wantError bool
	}{
		{name: "omitted defaults to erofs", want: "erofs"},
		{name: "erofs", format: "erofs", want: "erofs"},
		{name: "squashfs", format: "squashfs", want: "squashfs"},
		{name: "unknown", format: "ext4", wantError: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			uabPath := generateInfoUAB(t, c.format)

			out, err := captureStdout(t, func() error {
				return InfoRun(InfoArgs{InputFile: uabPath})
			})
			if c.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			var got struct {
				BundleFormat string `json:"bundleFormat"`
			}
			require.NoError(t, json.Unmarshal([]byte(out), &got))
			require.Equal(t, c.want, got.BundleFormat)

			out, err = captureStdout(t, func() error {
				return InfoRun(InfoArgs{
					InputFile:    uabPath,
					FormatOutput: "{{ .BundleFormat }}",
				})
			})
			require.NoError(t, err)
			require.Equal(t, c.want, out)
		})
	}
}
