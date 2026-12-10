package payload

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// CoreRecipe is a source build of a known component. Repositories, module
// names, binary destinations and build steps are owned by the node release.
type CoreRecipe struct {
	Engine       string `json:"engine"`
	Caddy        string `json:"caddy,omitempty"`
	XCaddy       string `json:"xcaddy,omitempty"`
	ForwardProxy string `json:"forwardproxy,omitempty"`
	ModuleTag    string `json:"moduleTag,omitempty"`
	ModuleCommit string `json:"moduleCommit,omitempty"`
	ToolsTag     string `json:"toolsTag,omitempty"`
	ToolsCommit  string `json:"toolsCommit,omitempty"`
	Commit       string `json:"commit,omitempty"`
}

var (
	moduleVersion  = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	forwardVersion = regexp.MustCompile(`^v0\.0\.0-[0-9]{14}-[0-9a-f]{12}$`)
	awgVersion     = regexp.MustCompile(`^v(3\.1|1\.0)\.[0-9]+(-[0-9]+)?$`)
)

func goVersion(s string) bool { return len(s) <= 64 && moduleVersion.MatchString(s) }

func (r CoreRecipe) Env(engine, arch string) ([]string, error) {
	if r.Engine != engine || (arch != "amd64" && arch != "arm64" && arch != "armv7") {
		return nil, errors.New("recipe engine or architecture mismatch")
	}
	switch engine {
	case "naive":
		if arch != "armv7" && goVersion(r.Caddy) && goVersion(r.XCaddy) && forwardVersion.MatchString(r.ForwardProxy) &&
			r == (CoreRecipe{Engine: engine, Caddy: r.Caddy, XCaddy: r.XCaddy, ForwardProxy: r.ForwardProxy}) {
			return []string{"CADDY_VERSION=" + r.Caddy, "XCADDY_VERSION=" + r.XCaddy, "FORWARDPROXY_VERSION=" + r.ForwardProxy}, nil
		}
	case "amneziawg":
		if len(r.ModuleTag) <= 64 && len(r.ToolsTag) <= 64 && awgVersion.MatchString(r.ModuleTag) && awgVersion.MatchString(r.ToolsTag) &&
			strings.HasPrefix(r.ModuleTag, "v3.1.") == strings.HasPrefix(r.ToolsTag, "v3.1.") &&
			commitShape.MatchString(r.ModuleCommit) && commitShape.MatchString(r.ToolsCommit) &&
			r == (CoreRecipe{Engine: engine, ModuleTag: r.ModuleTag, ToolsTag: r.ToolsTag, ModuleCommit: r.ModuleCommit, ToolsCommit: r.ToolsCommit}) {
			return []string{"AWG_MODULE_TAG=" + r.ModuleTag, "AWG_MODULE_SHA=" + r.ModuleCommit, "AWG_TOOLS_TAG=" + r.ToolsTag, "AWG_TOOLS_SHA=" + r.ToolsCommit}, nil
		}
	case "tproxy-server":
		if arch == "amd64" && commitShape.MatchString(r.Commit) && r == (CoreRecipe{Engine: engine, Commit: r.Commit}) {
			return []string{"TELEGRAM_WEB_COMMIT=" + r.Commit}, nil
		}
	}
	return nil, errors.New("invalid source recipe for this architecture")
}

func DecodeRecipeEnv(encoded, arch string) ([]string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return nil, err
	}
	var p struct {
		CoreRecipes map[string]CoreRecipe `json:"coreRecipes"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(p.CoreRecipes))
	for key := range p.CoreRecipes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var lines []string
	for _, key := range keys {
		marker, known := map[string]string{"naive": "NAIVE", "amneziawg": "AWG", "tproxy-server": "WEB"}[key]
		if !known {
			return nil, fmt.Errorf("unknown recipe engine %q", key)
		}
		env, err := p.CoreRecipes[key].Env(key, arch)
		if err != nil {
			lines = append(lines, "CORE_RECIPE_"+marker+"=unavailable")
			continue
		}
		lines = append(lines, "CORE_RECIPE_"+marker+"=1")
		lines = append(lines, env...)
	}
	return lines, nil
}
