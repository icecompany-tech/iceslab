package nodeinput

import "strings"

// These are the two legacy 1.x entries admitted by install-recipes.ts from
// packages/shared/src/core-versions.ts. The 3.1 family permits other commits.
const legacyModuleTag = "v1.0.20260611"
const legacyModuleCommit = "2a6e1a02ac024f54a23e18f894a279b7f870b8fb"
const legacyToolsTag = "v1.0.20260618-2"
const legacyToolsCommit = "61e741780e8465a67a7d7fb6cffe14a8a15d624a"

// The operator contract and the create parser share these recipe constraints.
const RecipeVersionPattern = `^v[0-9]+\.[0-9]+\.[0-9]+$`
const RecipeCommitPattern = `^[a-f0-9]{40}$`
const RecipeTagPattern = `^v(?:3\.1|1\.0)\.[0-9]+(?:-[0-9]+)?$`
const RecipeProxyPattern = `^v0\.0\.0-[0-9]{14}-[0-9a-f]{12}$`

// LegacyRecipePins returns the only 1.x combination accepted on creation.
func LegacyRecipePins() map[string]string {
	return map[string]string{"moduleTag": legacyModuleTag, "moduleCommit": legacyModuleCommit, "toolsTag": legacyToolsTag, "toolsCommit": legacyToolsCommit}
}

func recipes() rule {
	goVersion := str(0, 64, RecipeVersionPattern)
	commit := str(0, 0, RecipeCommitPattern)
	tag := str(0, 64, RecipeTagPattern)
	naive := obj(map[string]rule{"engine": one("naive"), "caddy": goVersion, "xcaddy": goVersion, "forwardproxy": str(0, 0, RecipeProxyPattern)}, "engine caddy xcaddy forwardproxy", true)
	awg := refine(obj(map[string]rule{"engine": one("amneziawg"), "moduleTag": tag, "moduleCommit": commit, "toolsTag": tag, "toolsCommit": commit}, "engine moduleTag moduleCommit toolsTag toolsCommit", true), func(v any) bool {
		m := v.(object)
		return strings.HasPrefix(m["moduleTag"].(string), "v3.1.") && strings.HasPrefix(m["toolsTag"].(string), "v3.1.") || m["moduleTag"] == legacyModuleTag && m["moduleCommit"] == legacyModuleCommit && m["toolsTag"] == legacyToolsTag && m["toolsCommit"] == legacyToolsCommit
	}, "Incompatible AmneziaWG module and tools")
	web := obj(map[string]rule{"engine": one("tproxy-server"), "commit": commit}, "engine commit", true)
	return obj(map[string]rule{"naive": naive, "amneziawg": awg, "tproxy-server": web}, "", true)
}
