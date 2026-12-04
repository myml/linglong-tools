package uab

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/myml/linglong-tools/v2/internal/safepath"
)

// maxInfoJSONSize 限制层内 info.json 的大小。
const maxInfoJSONSize = 4 << 20

// infoJSONName 是层目录下的包信息文件名。
const infoJSONName = "info.json"

// verifyBundleDigest 校验 bundle 段内容的 sha256 是否与 meta.digest 一致。
//
// 上游 uab-header 在挂载镜像前会做同样的校验，用于保证 meta 描述的镜像就是
// 实际打包进 UAB 的那一份（防止 meta 与 bundle 被拼装或损坏）。meta 未声明
// digest 时跳过，兼容旧产物。
func (u *UAB) verifyBundleDigest(bundle *elf.Section) error {
	if u.metadata.Digest == "" {
		return nil
	}

	h := sha256.New()
	if _, err := io.Copy(h, bundle.Open()); err != nil {
		return fmt.Errorf("read bundle section for digest: %w", err)
	}

	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, u.metadata.Digest) {
		return fmt.Errorf(
			"bundle digest mismatched: meta declares %s, section is %s",
			u.metadata.Digest, got,
		)
	}

	return nil
}

// openAppLayer 校验 erofs 内实际的应用层与 meta 声明是否一致，并返回该层目录
// 的句柄（调用方负责 Close）。
//
// 校验内容：
//   - layers/ 下只有 meta 声明的那个 id；
//   - 该 id 下存在 meta 声明的 module 目录；
//   - 层内 info.json 的所有字段与 meta.layers[i].info 一致。
//
// 这些信息决定签名写到哪里、以及 push 时按哪个身份上传，一旦两边不一致，
// 签名就会落到错误的层上，因此必须拒绝。
func (u *UAB) openAppLayer(root *safepath.Dir) (*os.File, error) {
	index, err := u.appLayerIndex()
	if err != nil {
		return nil, err
	}

	layer := u.metadata.Layers[index].Info
	if err := safepath.ValidateComponent(layer.ID); err != nil {
		return nil, fmt.Errorf("invalid layer id %q: %w", layer.ID, err)
	}
	if err := safepath.ValidateComponent(layer.Module); err != nil {
		return nil, fmt.Errorf("invalid layer module %q: %w", layer.Module, err)
	}

	layersDir, err := safepath.OpenDir(root.File(), "layers")
	if err != nil {
		return nil, fmt.Errorf("open layers dir: %w", err)
	}
	defer func() { _ = layersDir.Close() }()

	ids, err := layersDir.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read layers dir: %w", err)
	}
	if len(ids) != 1 || ids[0].Name() != layer.ID {
		return nil, fmt.Errorf(
			"layer layout mismatched: meta declares layers/%s, bundle contains %s",
			layer.ID, joinNames(ids),
		)
	}
	if !ids[0].IsDir() {
		return nil, fmt.Errorf("layer %s is not a directory", layer.ID)
	}

	idDir, err := safepath.OpenDir(layersDir, layer.ID)
	if err != nil {
		return nil, fmt.Errorf("open layer dir %s: %w", layer.ID, err)
	}
	defer func() { _ = idDir.Close() }()

	modDir, err := safepath.OpenDir(idDir, layer.Module)
	if err != nil {
		return nil, fmt.Errorf("open module dir %s/%s: %w", layer.ID, layer.Module, err)
	}

	infoFile, err := safepath.OpenFile(modDir, infoJSONName)
	if err != nil {
		_ = modDir.Close()
		return nil, fmt.Errorf("open %s: %w", infoJSONName, err)
	}

	data, err := io.ReadAll(io.LimitReader(infoFile, maxInfoJSONSize))
	_ = infoFile.Close()
	if err != nil {
		_ = modDir.Close()
		return nil, fmt.Errorf("read %s: %w", infoJSONName, err)
	}

	diffs, err := compareLayerInfo(u.rawLayerInfo(index), data)
	if err != nil {
		_ = modDir.Close()
		return nil, err
	}
	if len(diffs) > 0 {
		_ = modDir.Close()
		return nil, fmt.Errorf(
			"layer info mismatched for %s/%s: %s",
			layer.ID, layer.Module, strings.Join(diffs, "; "),
		)
	}

	return modDir, nil
}

// rawLayerInfo 返回 meta.layers[i].info 的原始 JSON 字段。
// 使用原始 JSON 而不是 types.LayerInfo，是因为后者只建模了部分字段
// （例如没有 command，permissions 也是空结构体），按结构体比较会漏掉差异。
func (u *UAB) rawLayerInfo(index int) map[string]any {
	if index < 0 || index >= len(u.rawInfos) {
		return nil
	}

	return u.rawInfos[index]
}

// compareLayerInfo 逐字段比较 meta 中的层信息与层内 info.json，返回差异列表。
func compareLayerInfo(metaInfo map[string]any, infoData []byte) ([]string, error) {
	var fileInfo map[string]any
	decoder := json.NewDecoder(bytes.NewReader(infoData))
	decoder.UseNumber()
	if err := decoder.Decode(&fileInfo); err != nil {
		return nil, fmt.Errorf("unmarshal %s: %w", infoJSONName, err)
	}

	meta := normalizeLayerInfo(metaInfo)
	file := normalizeLayerInfo(fileInfo)

	var diffs []string

	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		got, ok := file[k]
		if !ok {
			diffs = append(diffs, fmt.Sprintf("%s: meta=%v, %s=<missing>", k, meta[k], infoJSONName))
			continue
		}
		if !reflect.DeepEqual(meta[k], got) {
			diffs = append(diffs, fmt.Sprintf("%s: meta=%v, %s=%v", k, meta[k], infoJSONName, got))
		}
	}

	for _, k := range sortedKeys(file) {
		if _, ok := meta[k]; ok {
			continue
		}
		diffs = append(diffs, fmt.Sprintf("%s: meta=<missing>, %s=%v", k, infoJSONName, file[k]))
	}

	return diffs, nil
}

// normalizeLayerInfo 归一化两份 JSON，使等价的表示不会产生误报：
//   - id / appid 互为别名，缺失时相互补齐；
//   - 空值（null、""、空数组、空对象）统一删除，视为未设置。
func normalizeLayerInfo(info map[string]any) map[string]any {
	out := make(map[string]any, len(info))
	for k, v := range info {
		if isEmptyValue(v) {
			continue
		}
		out[k] = v
	}

	id, _ := out["id"].(string)
	appid, _ := out["appid"].(string)
	if id == "" && appid != "" {
		out["id"] = appid
	}
	if appid == "" && id != "" {
		out["appid"] = id
	}

	return out
}

func isEmptyValue(v any) bool {
	switch value := v.(type) {
	case nil:
		return true
	case string:
		return value == ""
	case []any:
		return len(value) == 0
	case map[string]any:
		return len(value) == 0
	default:
		return false
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	return keys
}

// joinNames 把目录项名字拼成便于阅读的列表。
func joinNames(entries []os.DirEntry) string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) == 0 {
		return "<empty>"
	}

	return strings.Join(names, ", ")
}
