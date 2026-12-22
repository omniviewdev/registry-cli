package packager

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// Match the host's visual pack bounds. Archive paths must also be portable.
const (
	visualCapability    = "visuals"
	visualPackSchema    = "omniview.visuals/v1"
	maxVisualPacks      = 32
	maxVisualPackBytes  = 4 << 20
	maxVisualAssets     = 1024
	maxVisualAssetBytes = 256 << 10
	maxVisualAssetTotal = 16 << 20
	maxVisualPathBytes  = 256
)

var (
	visualOwner = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	visualID    = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)
)

func validateVisuals(m *config.PluginMeta) error {
	i := slices.Index(m.Capabilities, visualCapability)
	if i < 0 {
		if m.Visuals != nil {
			return fmt.Errorf("plugin.yaml visuals declaration requires the visuals capability")
		}
		return nil
	}
	if slices.Contains(m.Capabilities[i+1:], visualCapability) {
		return fmt.Errorf("plugin.yaml repeats the visuals capability")
	}
	if m.Visuals == nil || len(m.Visuals.Packs) == 0 {
		return fmt.Errorf("plugin.yaml visuals capability requires nonempty visuals.packs")
	}
	if len(m.Visuals.Packs) > maxVisualPacks {
		return fmt.Errorf("plugin.yaml visuals.packs may contain at most %d paths", maxVisualPacks)
	}
	seen := make(map[string]int, len(m.Visuals.Packs))
	for i, name := range m.Visuals.Packs {
		if !validVisualPath(name) || !strings.HasPrefix(name, "visuals/") || path.Ext(name) != ".json" {
			return fmt.Errorf("plugin.yaml visuals.packs[%d] must be a canonical .json path under visuals/", i)
		}
		key := strings.ToLower(name)
		if first, duplicate := seen[key]; duplicate {
			return fmt.Errorf("plugin.yaml visuals.packs[%d] conflicts with visuals.packs[%d]", i, first)
		}
		seen[key] = i
	}
	return nil
}

func validVisualPath(name string) bool {
	return len(name) <= maxVisualPathBytes && name != "." && fs.ValidPath(name) &&
		!strings.ContainsAny(name, `\:<>"|?*`) && strings.IndexFunc(name, unicode.IsControl) < 0
}

// Only asset declarations select archive members. The host validates and
// applies the type styles and rules when it loads the pack.
type visualPackDocument struct {
	Schema      string           `json:"schema"`
	ID          string           `json:"id"`
	Assets      []visualAsset    `json:"assets"`
	Types       []visualObject   `json:"types"`
	Connections []visualObject   `json:"connections"`
	Rules       []visualObject   `json:"rules"`
	Provenance  visualProvenance `json:"provenance"`
}

type visualObject struct{}

func (*visualObject) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() != '{' {
		return fmt.Errorf("expected a visual rule or style object")
	}
	return dec.SkipValue()
}

type visualProvenance struct{}

func (*visualProvenance) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return dec.SkipValue()
}

type visualAsset struct {
	ID   string `json:"id"`
	File string `json:"file"`
	Mode string `json:"mode"`
}

func parseVisualPack(owner, name string, data []byte) (visualPackDocument, error) {
	var doc visualPackDocument
	if err := json.Unmarshal(data, &doc, json.RejectUnknownMembers(true)); err != nil {
		// The decoder's error quotes member names and values of the pack.
		return doc, errors.New("not a valid visual pack document: invalid JSON, an unknown member or a wrong type")
	}
	if doc.Schema != visualPackSchema {
		return doc, fmt.Errorf("schema must be %q", visualPackSchema)
	}
	prefix, id, ok := strings.Cut(doc.ID, "/")
	if !ok || len(doc.ID) > 128 || prefix != owner || !visualOwner.MatchString(prefix) || !visualID.MatchString(id) {
		return doc, fmt.Errorf("id must be in plugin %q's namespace", owner)
	}
	switch {
	case len(doc.Assets) > maxVisualAssets:
		return doc, fmt.Errorf("declares more than %d assets", maxVisualAssets)
	case len(doc.Types) > 4096:
		return doc, fmt.Errorf("declares more than 4096 type styles")
	case len(doc.Connections) > 256:
		return doc, fmt.Errorf("declares more than 256 connection rules")
	case len(doc.Rules) > 8192:
		return doc, fmt.Errorf("declares more than 8192 rules")
	}
	seen := make(map[string]int, len(doc.Assets))
	dir := path.Dir(name)
	for i := range doc.Assets {
		asset := &doc.Assets[i]
		if len(asset.ID) > 64 || !visualID.MatchString(asset.ID) {
			return doc, fmt.Errorf("assets[%d].id is invalid", i)
		}
		if first, duplicate := seen[asset.ID]; duplicate {
			return doc, fmt.Errorf("assets[%d].id repeats assets[%d].id", i, first)
		}
		seen[asset.ID] = i
		if asset.Mode != "mask" && asset.Mode != "image" {
			return doc, fmt.Errorf("assets[%d].mode must be mask or image", i)
		}
		ext := path.Ext(asset.File)
		if !validVisualPath(asset.File) || (ext != ".svg" && ext != ".png") || len(dir)+1+len(asset.File) > maxVisualPathBytes {
			return doc, fmt.Errorf("assets[%d].file must be a canonical relative .svg or .png path", i)
		}
		asset.File = dir + "/" + asset.File
	}
	return doc, nil
}

// Check directories as well as files so a pack built on a case-sensitive
// filesystem does not alias paths when extracted on a case-insensitive one.
func registerVisualPath(paths map[string]string, name string) error {
	for name != "." {
		key := strings.ToLower(name)
		if first, exists := paths[key]; exists {
			if first != name {
				return errors.New("conflicts with another declared path")
			}
			break
		}
		paths[key] = name
		name = path.Dir(name)
	}
	return nil
}

func (p *packageInputs) stageVisualPacks(root *os.Root) error {
	packs := p.meta.Visuals.Packs
	packIDs := make(map[string]int, len(packs))
	paths := make(map[string]string, len(packs))
	assetSizes := make(map[string]int)
	for i, name := range packs {
		key := fmt.Sprintf("visuals.packs[%d]", i)
		if err := registerVisualPath(paths, name); err != nil {
			return atKey(key, err)
		}
		data, err := readPackageInput(root, name, maxVisualPackBytes)
		if err != nil {
			return atKey(key, err)
		}
		doc, err := parseVisualPack(p.meta.ID, name, data)
		if err != nil {
			return atKey(key, err)
		}
		if first, duplicate := packIDs[doc.ID]; duplicate {
			return fmt.Errorf("%s repeats the pack id of visuals.packs[%d]", key, first)
		}
		packIDs[doc.ID] = i
		if err := p.addFile(name, data); err != nil {
			return err
		}
		total := 0
		for j, asset := range doc.Assets {
			size, cached := assetSizes[asset.File]
			var body []byte
			if !cached {
				err := registerVisualPath(paths, asset.File)
				if err == nil {
					body, err = readPackageInput(root, asset.File, maxVisualAssetBytes)
				}
				if err != nil {
					return atKey(fmt.Sprintf("%s: assets[%d].file", key, j), err)
				}
				size = len(body)
			}
			total += size
			if total > maxVisualAssetTotal {
				return fmt.Errorf("%s: assets exceed %d bytes", key, maxVisualAssetTotal)
			}
			if !cached {
				if err := p.addFile(asset.File, body); err != nil {
					return err
				}
				assetSizes[asset.File] = size
			}
		}
	}
	return nil
}
