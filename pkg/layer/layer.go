package layer

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/myml/linglong-tools/v2/internal/safepath"
	"github.com/myml/linglong-tools/v2/pkg/erofs"
	"github.com/myml/linglong-tools/v2/pkg/tarutils"
	"github.com/myml/linglong-tools/v2/pkg/types"
)

// 签名数据在 erofs 根目录下的相对路径
const signRelPath = "entries/share/deepin-elf-verify/.elfsign"

// maxMetaSize 限制 layer 元数据 JSON 的大小。长度字段由文件内容决定，
// 不设上限时一个声明 4 GiB 的头部就会导致巨量内存分配。
const maxMetaSize = 16 << 20

// ParseMetaInfo parse layer metainfo
// layer file format <head(chars 40 byte)> <json payload size(uint32 4 byte)> <json payload(varchar)> <erofs image> <sign data>
func ParseMetaInfo(r io.Reader) (*types.LayerFileMetaInfo, error) {
	var buff bytes.Buffer
	_, err := io.CopyN(&buff, r, int64(40))
	if err != nil {
		return nil, fmt.Errorf("read head: %w", err)
	}
	head := buff.String()
	buff.Reset()
	var size uint32
	err = binary.Read(r, binary.LittleEndian, &size)
	if err != nil {
		return nil, fmt.Errorf("read info size: %w", err)
	}
	if size > maxMetaSize {
		return nil, fmt.Errorf("layer info is too large: %d bytes, limit is %d bytes", size, maxMetaSize)
	}
	_, err = io.CopyN(&buff, r, int64(size))
	if err != nil {
		return nil, fmt.Errorf("read info data: %w", err)
	}
	var info types.LayerFileMetaInfo
	err = json.Unmarshal(buff.Bytes(), &info)
	if err != nil {
		return nil, fmt.Errorf("unmarshal info data: %w", err)
	}
	if len(info.Info.ID) > 0 {
		info.Info.Appid = info.Info.ID
	} else {
		info.Info.ID = info.Info.Appid
	}
	if len(info.Info.Appid) == 0 {
		return nil, fmt.Errorf("missing appid field in raw(%s)", buff.String())
	}
	info.Head = strings.TrimSpace(head)
	info.Raw = buff.String()
	return &info, nil
}

type Layer struct {
	filepath    string
	meta        *types.LayerFileMetaInfo
	erofsOffset int64
	erofsSize   uint64
	signOffset  int64
}

func NewLayer(filepath string) (*Layer, error) {
	f, err := os.Open(filepath)
	if err != nil {
		return nil, fmt.Errorf("open layer file: %w", err)
	}
	defer f.Close()
	var layerFile Layer
	layerFile.filepath = filepath
	// 读取信息
	layerFile.meta, err = ParseMetaInfo(f)
	if err != nil {
		return nil, fmt.Errorf("parse info: %w", err)
	}
	// 获取erofs偏移
	layerFile.erofsOffset, err = f.Seek(0, 1)
	if err != nil {
		return nil, fmt.Errorf("seek file: %w", err)
	}
	// 计算erofs大小
	if layerFile.meta.ErofsSize == 0 {
		finfo, err := f.Stat()
		if err != nil {
			return nil, fmt.Errorf("stat file: %w", err)
		}
		layerFile.signOffset = 0
		layerFile.erofsSize = uint64(finfo.Size() - layerFile.erofsOffset)
	} else {
		layerFile.erofsSize = layerFile.meta.ErofsSize
		layerFile.signOffset = layerFile.erofsOffset + int64(layerFile.meta.ErofsSize)
	}

	return &layerFile, nil
}

// 为了和uab保持一致，以及后续可能的变动
func (l *Layer) Close() error {
	return nil
}

func (l *Layer) HasSign() bool {
	return l.signOffset > 0
}

func (l *Layer) Extract(outputDir string) error {
	fsck, err := erofs.NewErofsCmd()
	if err != nil {
		return fmt.Errorf("create fsck command failed: %w", err)
	}
	err = fsck.Extract(l.filepath, outputDir, l.erofsOffset, int64(l.erofsSize))
	if err != nil {
		return fmt.Errorf("extract erofs failed: %w", err)
	}
	if !l.HasSign() {
		return nil
	}

	// erofs 镜像由外部提供，可以预置指向任意位置的符号链接。
	// 这里必须通过 safepath 在 outputDir 内部解析签名目录，不能直接拼接路径。
	root, err := safepath.Open(outputDir)
	if err != nil {
		return fmt.Errorf("open output dir: %w", err)
	}
	defer func() { _ = root.Close() }()

	signDir, err := root.MkdirAll(signRelPath, 0o755)
	if err != nil {
		return fmt.Errorf("create sign dir: %w", err)
	}
	defer func() { _ = signDir.Close() }()

	err = l.extractSignTo(signDir)
	if err != nil {
		return fmt.Errorf("extract sign data failed: %w", err)
	}
	return nil
}

// extractSignTo 把紧随 erofs 的签名 tar 解压到已安全打开的目录句柄。
func (l *Layer) extractSignTo(dir *os.File) error {
	f, err := l.openSignData()
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	return tarutils.ExtractTarTo(dir, f, tarutils.DefaultLimits)
}

func (l *Layer) ExtractSign(outputDir string) error {
	f, err := l.openSignData()
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	err = tarutils.ExtractTarWithLimits(f, outputDir, tarutils.DefaultLimits)
	if err != nil {
		return fmt.Errorf("extract sign data: %w", err)
	}
	return nil
}

// openSignData 打开 layer 文件并定位到签名数据起始位置，调用方负责 Close。
func (l *Layer) openSignData() (*os.File, error) {
	f, err := os.Open(l.filepath)
	if err != nil {
		return nil, fmt.Errorf("open layer file: %w", err)
	}
	_, err = f.Seek(l.signOffset, 0)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("seek sign data: %w", err)
	}
	return f, nil
}

// SaveBundle 将层中的文件系统镜像保存到 outputFile。
func (l *Layer) SaveBundle(outputFile string) error {
	return l.SaveErofs(outputFile)
}

func (l *Layer) SaveErofs(outputFile string) error {
	f, err := os.Open(l.filepath)
	if err != nil {
		return fmt.Errorf("open layer file: %w", err)
	}
	defer f.Close()
	_, err = f.Seek(l.erofsOffset, 0)
	if err != nil {
		return fmt.Errorf("seek sign data: %w", err)
	}
	outFile, err := os.Create(outputFile)
	if err != nil {
		return fmt.Errorf("create output file: %w", err)
	}
	defer outFile.Close()
	_, err = io.Copy(outFile, f)
	if err != nil {
		return fmt.Errorf("copy erofs data to output file: %w", err)
	}
	return nil
}

func (l *Layer) InsertSign(outputFile string, signDir string) error {
	var info = l.meta
	info.ErofsSize = l.erofsSize
	// 创建签名数据缓冲区
	var signDataBuff bytes.Buffer
	err := tarutils.CreateTar(&signDataBuff, signDir)
	if err != nil {
		return fmt.Errorf("create tar file: %w", err)
	}
	info.SignSize = uint64(signDataBuff.Len())

	// 创建签名后的layer文件
	signed, err := os.CreateTemp(filepath.Dir(outputFile), "signed_*.layer")
	if err != nil {
		return fmt.Errorf("open signed layer file: %w", err)
	}
	defer signed.Close()
	// 写入头信息
	n, err := signed.Write([]byte(info.Head))
	if err != nil {
		return fmt.Errorf("write head to signed layer file: %w", err)
	}
	_, err = signed.Write(bytes.Repeat([]byte{0}, 40-n))
	if err != nil {
		return fmt.Errorf("write padding to signed layer file: %w", err)
	}
	// 写入metainfo
	info.Raw = ""
	info.Head = ""
	meta, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("marshal info: %w", err)
	}
	err = binary.Write(signed, binary.LittleEndian, uint32(len(meta)))
	if err != nil {
		return fmt.Errorf("binary write meta size: %w", err)
	}
	_, err = signed.Write(meta)
	if err != nil {
		return fmt.Errorf("write meta to signed layer file: %w", err)
	}
	f, err := os.Open(l.filepath)
	if err != nil {
		return fmt.Errorf("open layer file: %w", err)
	}
	defer f.Close()
	_, err = f.Seek(l.erofsOffset, 0)
	if err != nil {
		return fmt.Errorf("seek sign data: %w", err)
	}
	// 写入erofs内容
	_, err = io.CopyN(signed, f, int64(info.ErofsSize))
	if err != nil {
		return fmt.Errorf("copy erofs content to signed layer file: %w", err)
	}
	// 写入签名数据
	_, err = signDataBuff.WriteTo(signed)
	if err != nil {
		return fmt.Errorf("write sign data to signed layer file: %w", err)
	}
	err = signed.Close()
	if err != nil {
		return fmt.Errorf("close signed layer file: %w", err)
	}
	err = os.Chmod(signed.Name(), 0644)
	if err != nil {
		return fmt.Errorf("change mode of signed layer file: %w", err)
	}
	err = os.Rename(signed.Name(), outputFile)
	if err != nil {
		return fmt.Errorf("rename signed layer file: %w", err)
	}
	return nil
}
