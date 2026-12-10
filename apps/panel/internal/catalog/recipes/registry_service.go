package recipes

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

type Registry struct { FetchedAt string `json:"fetchedAt"`; Source string `json:"source"`; Recipes []RegistryRecipe `json:"recipes"`; Stale bool `json:"stale"`; Sources []RegistrySource `json:"sources"`; Hidden []string `json:"hidden"` }
type RegistrySource struct { ID string `json:"id"`; Name string `json:"name"`; OK bool `json:"ok"`; Problems []string `json:"problems,omitempty"` }

func (s *Store) Registry(ctx context.Context, protocol, region string) (Registry, error) {
	builtin, err := builtinRegistryRecipes(); if err != nil { return Registry{}, err }
	mine, err := s.ListMine(ctx); if err != nil { return Registry{}, err }
	operator := make([]RegistryRecipe, 0, len(mine)); for _, row := range mine { var r RegistryRecipe; if err := json.Unmarshal(row.Body, &r); err != nil { continue }; r["id"] = row.ID; operator = append(operator, r) }
	sources, err := s.Sources(ctx); if err != nil { return Registry{}, err }
	results := make([]registrySourceResult, 0, len(sources)); statuses := make([]RegistrySource, 0, len(sources)); stale := false; latest := time.Time{}
	for _, source := range sources {
		if !source.Enabled { continue }
		if source.Trusted { results = append(results, registrySourceResult{ID:source.ID,Name:source.Name,Trusted:true,Recipes:builtin}); statuses=append(statuses,RegistrySource{ID:source.ID,Name:source.Name,OK:true}); continue }
		entry := s.cache.get(ctx, source.URL); stale = stale || entry.failed; statuses = append(statuses, RegistrySource{ID:source.ID,Name:source.Name,OK:!entry.failed,Problems:entry.problems}); results=append(results,registrySourceResult{ID:source.ID,Name:source.Name,Trusted:source.Trusted,Recipes:entry.recipes,Failed:entry.failed,Problems:entry.problems}); if entry.fetched.After(latest){latest=entry.fetched}
	}
	recipes, live := mergeRegistryRecipes(operator, results, builtin, protocol, region); hidden, err := s.Hidden(ctx); if err != nil { return Registry{}, err }; liveSet:=map[string]struct{}{}; for _, id:=range live {liveSet[id]=struct{}{}}; visible:=make([]string,0,len(hidden)); for _,id:=range hidden {if _,ok:=liveSet[id];ok {visible=append(visible,id)}}
	fetched := ""; if !latest.IsZero(){fetched=latest.UTC().Format(time.RFC3339Nano)}; sourceName := "none"; if len(statuses)>0 {sourceName=statuses[0].Name}
	return Registry{FetchedAt:fetched,Source:sourceName,Recipes:recipes,Stale:stale,Sources:statuses,Hidden:visible},nil
}

func validateRegistryRecipe(r RegistryRecipe) error {
	v, _ := r["schemaVersion"].(float64); id, _ := r["id"].(string); protocol, _ := r["protocol"].(string); name, _ := r["name"].(string); engine, _ := r["engine"].(string)
	if v != 2 || id == "" || protocol == "" || name == "" || engine == "" { return fmt.Errorf("invalid recipe schema") }
	if ok, _ := regexp.MatchString(`^[a-z0-9][a-z0-9-]*$`, id); !ok || len(id) > 64 { return fmt.Errorf("invalid recipe id") }
	for _, key := range []string{"emoji", "description", "details"} { if text, ok := r[key].(string); !ok || text == "" { return fmt.Errorf("missing recipe %s", key) } }
	for _, key := range []string{"dpiResistance", "speed"} { rating, ok := r[key].(float64); if !ok || rating < 1 || rating > 5 || rating != float64(int(rating)) { return fmt.Errorf("invalid recipe %s", key) } }
	if _, ok := r["apply"].(map[string]any); !ok { return fmt.Errorf("recipe %q has invalid apply", id) }
	apply := r["apply"].(map[string]any); if len(apply) > 40 { return fmt.Errorf("recipe %q has too many apply keys", id) }; keyRE:=regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]*$`); common:=map[string]bool{"protocol":true,"engine":true,"name":true,"description":true,"enabled":true}; for key,val:=range apply {if len(key)>48||!keyRE.MatchString(key)||common[key]{return fmt.Errorf("recipe %q has invalid apply key",id)};switch v:=val.(type){case string:if len(v)>512{return fmt.Errorf("recipe %q apply value too long",id)};case float64,bool:default:_=v;return fmt.Errorf("recipe %q apply value is not scalar",id)}}
	if values, ok := r["randomize"].([]any); ok { if len(values)>16{return fmt.Errorf("recipe %q has too many randomize entries",id)}; for _,raw:=range values {m,ok:=raw.(map[string]any);if !ok{return fmt.Errorf("recipe %q has invalid randomize",id)};field,_:=m["field"].(string);kind,_:=m["kind"].(string);if len(field)<1||len(field)>48||!keyRE.MatchString(field)||!(kind=="token8"||kind=="path"||kind=="password16"||kind=="awgHeader"){return fmt.Errorf("recipe %q has invalid randomize",id)}} }
	if notes, ok := r["notes"].([]any); ok {if len(notes)>16{return fmt.Errorf("recipe %q has too many notes",id)};for _,n:=range notes{if text,ok:=n.(string);!ok||len(text)>400{return fmt.Errorf("recipe %q has invalid note",id)}}}
	if region, ok := r["region"].(string); ok && region!="GLOBAL"&&region!="RU"&&region!="IR"&&region!="CN"&&region!="BY"&&region!="OTHER" {return fmt.Errorf("recipe %q has invalid region",id)}
	if version, ok := r["minPanelVersion"].(string); ok {if !regexp.MustCompile(`^\d+\.\d+\.\d+`).MatchString(version){return fmt.Errorf("recipe %q has invalid minPanelVersion",id)}}
	if protocol == "xray" { if sub, ok := r["subprotocol"].(string); !ok || sub == "" { return fmt.Errorf("recipe %q requires xray subprotocol", id) } } else if _, ok := r["subprotocol"]; ok { return fmt.Errorf("recipe %q has unexpected subprotocol", id) }
	if apply, ok := r["apply"].(map[string]any); ok && protocol == "xray" { if sub, ok := r["subprotocol"].(string); ok { if applied, ok := apply["xraySubprotocol"].(string); ok && applied != sub { return fmt.Errorf("recipe %q xraySubprotocol contradicts subprotocol", id) }; if sub == "vmess" { if security, ok := apply["xraySecurity"].(string); ok && security == "reality" { return fmt.Errorf("recipe %q vmess cannot use reality", id) } } } }
	return nil
}
