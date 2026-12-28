package apix

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// OpenAPI is the OpenAPI 3.1 description of the operations with a Path, built from their Go
// types (the schemas are JSON Schema 2020-12, which OpenAPI 3.1 uses as is). Register serves it
// at Prefix+"openapi.json".
func (s *Set) OpenAPI(h HTTP) map[string]any {
	info := map[string]any{"title": h.Info.Title, "version": h.Info.Version}
	if info["title"] == "" {
		info["title"] = "API"
	}
	if info["version"] == "" {
		info["version"] = "dev"
	}
	if h.Info.Description != "" {
		info["description"] = h.Info.Description
	}
	errSchema := toMap(schemaOf(typeOf[errorBody]()).schema)
	doc := map[string]any{
		"openapi": "3.1.0",
		"info":    info,
		"components": map[string]any{
			"schemas": map[string]any{"Error": errSchema},
			"responses": map[string]any{"Error": map[string]any{
				"description": "a refused request",
				"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}},
			}},
		},
	}
	schemes := securitySchemes(h)
	if len(schemes) > 0 {
		doc["components"].(map[string]any)["securitySchemes"] = schemes
	}
	if h.Info.ServerURL != "" {
		doc["servers"] = []any{map[string]any{"url": h.Info.ServerURL}}
	}
	paths := map[string]any{}
	for _, m := range s.Metas() {
		if m.Path == "" {
			continue
		}
		key := wildcardRe.ReplaceAllString(m.Path, "{$1}")
		item, _ := paths[key].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[key] = item
		}
		item[strings.ToLower(m.Method)] = operationDoc(m, schemes)
	}
	doc["paths"] = paths
	return doc
}

// securitySchemes of the description: bearer (unless CookieOnly) and the session cookie.
func securitySchemes(h HTTP) map[string]any {
	schemes := map[string]any{}
	if h.Auth == nil {
		return schemes
	}
	if !h.CookieOnly {
		schemes["bearer"] = map[string]any{"type": "http", "scheme": "bearer"}
	}
	if h.Cookie != "" {
		schemes["session"] = map[string]any{"type": "apiKey", "in": "cookie", "name": h.Cookie}
	}
	return schemes
}

func operationDoc(m Meta, schemes map[string]any) map[string]any {
	op := map[string]any{"operationId": m.Name, "summary": m.Title}
	if m.Title == "" {
		op["summary"] = strings.ReplaceAll(m.Name, "_", " ")
	}
	if m.Description != "" {
		op["description"] = m.Description
	}
	if m.Group != "" {
		op["tags"] = []any{m.Group}
	}
	if len(schemes) > 0 {
		var sec []any
		for _, name := range []string{"bearer", "session"} {
			if schemes[name] != nil {
				sec = append(sec, map[string]any{name: []any{}})
			}
		}
		if m.Public {
			sec = append(sec, map[string]any{})
		}
		op["security"] = sec
	}
	in := m.Input
	required := in.Required
	inPath := pathParams(m.Path)
	var params []any
	for _, name := range inPath {
		schema := map[string]any{"type": "string"}
		if p := in.Properties[name]; p != nil {
			schema = toMap(p)
		}
		params = append(params, map[string]any{"name": name, "in": "path", "required": true, "schema": schema})
	}
	rest := copyProps(in.Properties, inPath)
	bodyless := m.Method == http.MethodGet || m.Method == http.MethodDelete || m.Method == http.MethodHead || m.Handler != nil
	if bodyless {
		for _, name := range propOrder(in, rest) {
			p := toMap(rest[name])
			param := map[string]any{"name": name, "in": "query", "schema": p}
			if slices.Contains(required, name) {
				param["required"] = true
			}
			if d, ok := p["description"]; ok {
				param["description"] = d
			}
			if slices.Contains(schemaTypes(rest[name]), "array") {
				param["style"], param["explode"] = "form", true
			}
			params = append(params, param)
		}
	}
	if len(params) > 0 {
		op["parameters"] = params
	}
	switch {
	case m.Handler != nil && m.RequestContent != "":
		op["requestBody"] = map[string]any{"required": true, "content": map[string]any{
			m.RequestContent: map[string]any{"schema": map[string]any{"type": "string", "contentMediaType": m.RequestContent}},
		}}
	case !bodyless && len(rest) > 0:
		body := &jsonschema.Schema{Type: "object", Properties: rest, AdditionalProperties: in.AdditionalProperties,
			PropertyOrder: in.PropertyOrder, Description: in.Description}
		for _, r := range required {
			if !slices.Contains(inPath, r) {
				body.Required = append(body.Required, r)
			}
		}
		op["requestBody"] = map[string]any{"required": len(body.Required) > 0, "content": map[string]any{
			"application/json": map[string]any{"schema": toMap(body)},
		}}
	}
	ok := map[string]any{"description": "OK"}
	switch {
	case m.Status == http.StatusNoContent:
	case m.Handler != nil:
		if m.ResponseContent != "" {
			ok["content"] = map[string]any{m.ResponseContent: map[string]any{}}
		}
	default:
		ok["content"] = map[string]any{"application/json": map[string]any{"schema": toMap(m.Output)}}
	}
	op["responses"] = map[string]any{
		strconv.Itoa(m.Status): ok,
		"default":              map[string]any{"$ref": "#/components/responses/Error"},
	}
	return op
}

// propOrder: the names of props in the struct's field order.
func propOrder(in *jsonschema.Schema, props map[string]*jsonschema.Schema) []string {
	var names []string
	for _, n := range in.PropertyOrder {
		if props[n] != nil {
			names = append(names, n)
		}
	}
	var rest []string
	for n := range props {
		if !slices.Contains(names, n) {
			rest = append(rest, n)
		}
	}
	slices.Sort(rest)
	return append(names, rest...)
}

func toMap(s *jsonschema.Schema) map[string]any {
	b, err := json.Marshal(s)
	if err != nil {
		panic("apix: a schema: " + err.Error())
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}
