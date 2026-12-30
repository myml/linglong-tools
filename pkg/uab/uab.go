package uab

import (
	"bytes"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/myml/linglong-tools/v2/internal/safepath"
	"github.com/myml/linglong-tools/v2/pkg/erofs"
	"github.com/myml/linglong-tools/v2/pkg/squashfs"
	"github.com/myml/linglong-tools/v2/pkg/tarutils"
	"github.com/myml/linglong-tools/v2/pkg/types"
)

const (
	metaSectionName = "linglong.meta"
	bundleKey       = "bundle"
	bundleFormatKey = "bundleFormat"
	signSectionName = "linglong.bundle.sign"
	signRelPath     = "entries/share/deepin-elf-verify/.elfsign"

	// maxMetaSize 限制 linglong.meta 段的大小。meta 是外部不可信输入，
	// 过大的段既没有合法用途，也可能被用来耗尽内存。
	maxMetaSize = 16 << 20
)

type UAB struct {
	path     string
	metadata types.UABFileMetaInfo
	// rawInfos 保存 meta.layers[i].info 的原始 JSON，用于和层内 info.json 逐字段比对。
	rawInfos []map[string]any
}

func Open(file string) (*UAB, error) {
	if filepath.Ext(file) != ".uab" {
		return nil, fmt.Errorf("%s isn't a UAB file", file)
	}

	meta, rawInfos, err := readMetaInfo(file)
	if err != nil {
		return nil, err
	}

	return &UAB{path: file, metadata: meta, rawInfos: rawInfos}, nil
}

func readMetaInfo(path string) (types.UABFileMetaInfo, []map[string]any, error) {
	var meta types.UABFileMetaInfo
	var rawInfos []map[string]any

	f, err := elf.Open(path)
	if err != nil {
		return meta, nil, fmt.Errorf("open elf %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	section := f.Section(metaSectionName)
	if section == nil {
		return meta, nil, fmt.Errorf("no %s section", metaSectionName)
	}

	if section.Size > maxMetaSize {
		return meta, nil, fmt.Errorf(
			"%s section is too large: %d bytes, limit is %d bytes",
			metaSectionName, section.Size, maxMetaSize,
		)
	}

	// 段头同样由攻击者控制，必须确认段完全落在文件内；先做减法避免
	// section.Offset + section.Size 溢出。
	fileInfo, err := os.Stat(path)
	if err != nil {
		return meta, nil, fmt.Errorf("stat uab file %s: %w", path, err)
	}
	fileSize := uint64(fileInfo.Size())
	if section.Offset > fileSize || section.Size > fileSize-section.Offset {
		return meta, nil, fmt.Errorf(
			"%s section is out of bounds: offset %d, size %d, file size %d",
			metaSectionName, section.Offset, section.Size, fileSize,
		)
	}

	data, err := io.ReadAll(section.Open())
	if err != nil {
		return meta, nil, fmt.Errorf("read %s section: %w", metaSectionName, err)
	}

	if err := json.Unmarshal(data, &meta); err != nil {
		return meta, nil, fmt.Errorf("unmarshal %s section: %w", metaSectionName, err)
	}

	rawInfos, err = decodeRawLayerInfos(data)
	if err != nil {
		return meta, nil, err
	}

	return meta, rawInfos, nil
}

// decodeRawLayerInfos 保留 meta.layers[].info 的原始字段，供与 info.json 比对。
func decodeRawLayerInfos(data []byte) ([]map[string]any, error) {
	var raw struct {
		Layers []struct {
			Info map[string]any `json:"info"`
		} `json:"layers"`
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode raw %s layers: %w", metaSectionName, err)
	}

	infos := make([]map[string]any, 0, len(raw.Layers))
	for i := range raw.Layers {
		infos = append(infos, raw.Layers[i].Info)
	}

	return infos, nil
}

func (u *UAB) Close() error {
	return nil
}

func (u *UAB) MetaInfo() types.UABFileMetaInfo {
	return u.metadata
}

// BundleFormat 返回 bundle 段的文件系统格式。
// 未声明 bundleFormat 的旧 UAB 按 EROFS 处理。
func (u *UAB) BundleFormat() (string, error) {
	format, ok := u.metadata.Sections[bundleFormatKey]
	if !ok {
		return types.BundleFormatErofs, nil
	}

	switch format {
	case types.BundleFormatErofs, types.BundleFormatSquashfs:
		return format, nil
	default:
		return "", fmt.Errorf(
			"unsupported bundle format %q, supported formats: %s, %s",
			format, types.BundleFormatErofs, types.BundleFormatSquashfs,
		)
	}
}

func (u *UAB) openELF() (*elf.File, error) {
	f, err := elf.Open(u.path)
	if err != nil {
		return nil, fmt.Errorf("open elf %s: %w", u.path, err)
	}

	return f, nil
}

func (u *UAB) bundleSection(f *elf.File) (*elf.Section, error) {
	name, exist := u.metadata.Sections[bundleKey]
	if !exist {
		return nil, fmt.Errorf("couldn't find %q section name in metadata", bundleKey)
	}

	section := f.Section(name)
	if section == nil {
		return nil, fmt.Errorf("couldn't find section %s in %s", name, u.path)
	}

	return section, nil
}

func (u *UAB) Extract(outputDir string) error {
	f, err := u.openELF()
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	bundle, err := u.bundleSection(f)
	if err != nil {
		return err
	}

	// 【安全】校验 bundle 与 meta.digest 一致：两者不一致说明 UAB 被拼装或损坏
	if err := u.verifyBundleDigest(bundle); err != nil {
		return err
	}

	format, err := u.BundleFormat()
	if err != nil {
		return err
	}

	// 解压应用数据
	switch format {
	case types.BundleFormatErofs:
		fsck, err := erofs.NewErofsCmd()
		if err != nil {
			return fmt.Errorf("create fsck command failed: %w", err)
		}
		if err := fsck.Extract(u.path, outputDir, int64(bundle.Offset), int64(bundle.Size)); err != nil {
			return fmt.Errorf("extract erofs failed: %w", err)
		}
	case types.BundleFormatSquashfs:
		cmd, err := squashfs.NewSquashfsCmd()
		if err != nil {
			return fmt.Errorf("create unsquashfs command failed: %w", err)
		}
		if err := cmd.Extract(u.path, outputDir, int64(bundle.Offset), int64(bundle.Size)); err != nil {
			return fmt.Errorf("extract squashfs failed: %w", err)
		}
	}
	// 解压签名数据
	sign := f.Section(signSectionName)
	if sign == nil {
		return nil
	}

	appLayerPath, err := u.AppLayerPath()
	if err != nil {
		return fmt.Errorf("get app layer path error: %w", err)
	}

	// erofs 解压出的目录树完全由 UAB 内容决定，可能包含指向输出目录之外的
	// 符号链接。不能直接拼接路径后 MkdirAll，也不能用 os.Open 打开拼接出的
	// 应用层目录（其祖先可能是逃逸链接）；以 outputDir 为根安全解析整条路径。
	outputRoot, err := safepath.Open(outputDir)
	if err != nil {
		return fmt.Errorf("open output dir %s: %w", outputDir, err)
	}
	defer func() { _ = outputRoot.Close() }()

	// 【安全】确认 erofs 内的层目录与 info.json 确实对应 meta 声明的那一层，
	// 否则签名会被写到错误的层上。
	appLayerDir := filepath.Join(outputDir, appLayerPath)
	appLayer, err := u.openAppLayer(outputRoot)
	if err != nil {
		return fmt.Errorf("verify app layer %s: %w", appLayerDir, err)
	}
	defer func() { _ = appLayer.Close() }()

	signDir, err := safepath.MkdirAll(appLayer, signRelPath, 0o755)
	if err != nil {
		return fmt.Errorf("create sign dir %s: %w", signRelPath, err)
	}
	defer func() { _ = signDir.Close() }()

	if err := tarutils.ExtractTarTo(signDir, sign.Open(), tarutils.DefaultLimits); err != nil {
		return fmt.Errorf("extract uab sign: %w", err)
	}

	return nil
}

// InsertSign 插入签名到uab文件中
func (u *UAB) InsertSign(dataDir string, update bool) error {
	hasSign := u.HasSign()
	if hasSign && !update {
		return errors.New("sign section already exists, you could update it")
	}

	if !hasSign && update {
		return errors.New("no sign section to update")
	}

	signFile, err := os.CreateTemp("", "linglong-sign-*.tar")
	if err != nil {
		return fmt.Errorf("create sign file failed: %w", err)
	}

	defer func() { _ = os.Remove(signFile.Name()) }()
	defer func() { _ = signFile.Close() }()

	if err := tarutils.CreateTar(signFile, dataDir); err != nil {
		return fmt.Errorf("create tar file error: %w", err)
	}

	info, err := signFile.Stat()
	if err != nil {
		return fmt.Errorf("stat sign file error: %w", err)
	}

	if _, err := signFile.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek sign file error: %w", err)
	}

	target, err := os.OpenFile(u.path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open uab file for writing: %w", err)
	}
	defer func() { _ = target.Close() }()

	if err := writeELFSection(target, signSectionName, signFile, uint64(info.Size()), update); err != nil {
		return fmt.Errorf("insert sign section: %w", err)
	}

	return nil
}

// HasSign 返回uab是否包含签名
func (u *UAB) HasSign() bool {
	f, err := u.openELF()
	if err != nil {
		return false
	}

	defer func() { _ = f.Close() }()
	return f.Section(signSectionName) != nil
}

func (u *UAB) SignSize() uint64 {
	f, err := u.openELF()
	if err != nil {
		return 0
	}

	defer func() { _ = f.Close() }()
	if section := f.Section(signSectionName); section != nil {
		return section.Size
	}

	return 0
}

func (u *UAB) AppInfo() (types.LayerInfo, error) {
	index, err := u.appLayerIndex()
	if err != nil {
		return types.LayerInfo{}, err
	}

	return u.metadata.Layers[index].Info, nil
}

// appLayerIndex 返回应当使用的层在 meta.layers 中的下标。
//
// 多个 app 层只支持一个：合法产物里同一应用的不同 module（如 binary/develop）
// 会产生多个 app 层，这种情况需要重新导出或在后续版本提供显式选择参数。
func (u *UAB) appLayerIndex() (int, error) {
	appIndex := -1
	for i := range u.metadata.Layers {
		if u.metadata.Layers[i].Info.Kind != "app" {
			continue
		}
		if appIndex >= 0 {
			return -1, fmt.Errorf(
				"uab contains %d app layers (%s/%s and %s/%s), exactly one is supported",
				2,
				u.metadata.Layers[appIndex].Info.ID, u.metadata.Layers[appIndex].Info.Module,
				u.metadata.Layers[i].Info.ID, u.metadata.Layers[i].Info.Module,
			)
		}
		appIndex = i
	}

	if appIndex >= 0 {
		return appIndex, nil
	}

	if len(u.metadata.Layers) != 1 {
		return -1, fmt.Errorf(
			"couldn't find app layer and runtime-only UAB contains %d layers, expected 1",
			len(u.metadata.Layers),
		)
	}

	if u.metadata.Layers[0].Info.Kind == "runtime" {
		return 0, nil
	}

	return -1, errors.New("couldn't find app or runtime layer in layers")
}

func (u *UAB) AppLayerPath() (string, error) {
	info, err := u.AppInfo()
	if err != nil {
		return "", err
	}

	// id / module 会作为目录名使用，必须拒绝空值、分隔符以及 ".." 等取值。
	if err := safepath.ValidateComponent(info.ID); err != nil {
		return "", fmt.Errorf("invalid layer id %q: %w", info.ID, err)
	}
	if err := safepath.ValidateComponent(info.Module); err != nil {
		return "", fmt.Errorf("invalid layer module %q: %w", info.Module, err)
	}

	return filepath.Join("layers", info.ID, info.Module), nil
}

// ExtractSign 解压签名数据到指定目录
func (u *UAB) ExtractSign(outputDir string) error {
	f, err := u.openELF()
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	sign := f.Section(signSectionName)
	if sign == nil {
		return fmt.Errorf("couldn't find section %s in %s", signSectionName, u.path)
	}

	if err := tarutils.ExtractTarWithLimits(sign.Open(), outputDir, tarutils.DefaultLimits); err != nil {
		return fmt.Errorf("extract sign data: %w", err)
	}

	return nil
}

// SaveBundle 将 bundle 段导出到 outputFile。
func (u *UAB) SaveBundle(outputFile string) error {
	f, err := u.openELF()
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	bundle, err := u.bundleSection(f)
	if err != nil {
		return err
	}

	out, err := os.Create(outputFile)
	if err != nil {
		return fmt.Errorf("create output file: %w", err)
	}
	defer func() { _ = out.Close() }()

	if _, err := io.Copy(out, bundle.Open()); err != nil {
		return fmt.Errorf("write to output file: %w", err)
	}

	return nil
}

// SaveErofs 保留旧方法名，实际导出的是 linglong.bundle 段。
// 新代码应使用 SaveBundle。
func (u *UAB) SaveErofs(outputFile string) error {
	return u.SaveBundle(outputFile)
}
