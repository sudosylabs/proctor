// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package route

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sudosylabs/proctor/server/model"
)

// The route-path vocabulary is private so gorilla/mux syntax never leaks into
// endpoint declarations.

type parameterKind uint8

const (
	parameterCanonicalID parameterKind = iota + 1
	parameterProviderID
	parameterPositiveSequence
	parameterCanonicalUUID
	parameterPluginID
	parameterAssistantTag
	parameterSettingsCategory
	parameterHostname
	parameterItemType
)

type pathPart interface {
	compile() (template string, normalized string, err error)
}

type pathLiteral string

func literal(value string) pathPart { return pathLiteral(value) }

func (p pathLiteral) compile() (string, string, error) {
	value := string(p)
	if !regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`).MatchString(value) {
		return "", "", fmt.Errorf("path literal %q is not canonical", value)
	}
	return value, value, nil
}

type pathParameter struct {
	name string
	kind parameterKind
}

func canonicalID(name string) pathPart {
	return pathParameter{name: name, kind: parameterCanonicalID}
}

func canonicalUUID(name string) pathPart {
	return pathParameter{name: name, kind: parameterCanonicalUUID}
}

func positiveSequence(name string) pathPart {
	return pathParameter{name: name, kind: parameterPositiveSequence}
}

func providerID(name string) pathPart {
	return pathParameter{name: name, kind: parameterProviderID}
}

func pluginID(name string) pathPart {
	return pathParameter{name: name, kind: parameterPluginID}
}

func (p pathParameter) compile() (string, string, error) {
	if !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(p.name) {
		return "", "", fmt.Errorf("path parameter name %q is not canonical", p.name)
	}
	var pattern, normalized string
	switch p.kind {
	case parameterCanonicalID:
		pattern = canonicalIDRoutePattern()
		normalized = "canonical_id"
	case parameterCanonicalUUID:
		pattern = "[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}"
		normalized = "canonical_uuid"
	case parameterPositiveSequence:
		pattern = "[1-9][0-9]{0,15}"
		normalized = "positive_sequence"
	case parameterProviderID:
		pattern = providerIDRoutePattern()
		normalized = "provider_id"
	case parameterSettingsCategory:
		pattern = "[A-Za-z][A-Za-z0-9]{0,63}"
		normalized = "settings_category"
	case parameterHostname:
		pattern = "[^/]{1,255}"
		normalized = "hostname"
	case parameterAssistantTag:
		pattern = "assistant:[1-9][0-9]{0,9}"
		normalized = "assistant_tag"
	case parameterPluginID:
		pattern = "[a-z][a-z0-9.-]{0,63}"
		normalized = "plugin_id"
	case parameterItemType:
		pattern = "[a-z][a-z_]{0,31}"
		normalized = "item_type"
	default:
		return "", "", fmt.Errorf("path parameter %q has unsupported parameter kind %d", p.name, p.kind)
	}
	return "{" + p.name + ":" + pattern + "}", "{" + normalized + "}", nil
}

type routePath struct {
	parts       []pathPart
	rootMounted bool
	// err is reported at compile time, so a bad template fails New rather
	// than package initialisation.
	err error
}

// path parses a route template relative to the API root. The template starts
// with "/" and has no trailing slash. A plain segment is a canonical literal;
// "{name}" is a canonical identifier parameter; "{name:uuid}",
// "{name:sequence}" and "{name:provider}" select a canonical UUID, a positive
// sequence number and a provider identifier; "{name:item_type}" is a
// lowercase type name such as academic_unit, which the use case checks.
func path(template string) routePath {
	parts, err := parsePathTemplate(template)
	return routePath{parts: parts, err: err}
}

// rootPath parses a route template like path but mounts it at the server root
// instead of under the API prefix.
func rootPath(template string) routePath {
	parts, err := parsePathTemplate(template)
	return routePath{parts: parts, err: err, rootMounted: true}
}

func parsePathTemplate(template string) ([]pathPart, error) {
	if !strings.HasPrefix(template, "/") {
		return nil, fmt.Errorf("route template %q must start with /", template)
	}

	segments := strings.Split(template[1:], "/")
	parts := make([]pathPart, 0, len(segments))
	for _, segment := range segments {
		if segment == "" {
			return nil, fmt.Errorf("route template %q has an empty segment", template)
		}

		if !strings.ContainsAny(segment, "{}") {
			parts = append(parts, literal(segment))
			continue
		}

		if !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
			return nil, fmt.Errorf("route template %q has a malformed parameter %q", template, segment)
		}

		name, kind, hasKind := strings.Cut(segment[1:len(segment)-1], ":")
		if strings.ContainsAny(name, "{}:") || strings.ContainsAny(kind, "{}:") {
			return nil, fmt.Errorf("route template %q has a malformed parameter %q", template, segment)
		}

		switch {
		case !hasKind:
			parts = append(parts, canonicalID(name))
		case kind == "uuid":
			parts = append(parts, canonicalUUID(name))
		case kind == "sequence":
			parts = append(parts, positiveSequence(name))
		case kind == "settings_category":
			parts = append(parts, pathParameter{name: name, kind: parameterSettingsCategory})
		case kind == "hostname":
			parts = append(parts, pathParameter{name: name, kind: parameterHostname})
		case kind == "provider":
			parts = append(parts, providerID(name))
		case kind == "assistant-tag":
			parts = append(parts, pathParameter{name: name, kind: parameterAssistantTag})
		case kind == "plugin":
			parts = append(parts, pluginID(name))
		case kind == "item_type":
			parts = append(parts, pathParameter{name: name, kind: parameterItemType})
		default:
			return nil, fmt.Errorf("route template %q has unknown parameter kind %q", template, kind)
		}
	}

	return parts, nil
}

func (p routePath) compile(apiPrefix string) (string, string, error) {
	if p.err != nil {
		return "", "", p.err
	}
	if apiPrefix == "" || !strings.HasPrefix(apiPrefix, "/") || strings.HasSuffix(apiPrefix, "/") {
		return "", "", fmt.Errorf("API prefix %q is not canonical", apiPrefix)
	}
	if len(p.parts) == 0 {
		return "", "", errors.New("route path is empty")
	}
	template := make([]string, 0, len(p.parts))
	normalized := make([]string, 0, len(p.parts))
	for _, part := range p.parts {
		if part == nil {
			return "", "", errors.New("route path contains a nil part")
		}
		compiled, shape, err := part.compile()
		if err != nil {
			return "", "", err
		}
		template = append(template, compiled)
		normalized = append(normalized, shape)
	}
	prefix := apiPrefix
	if p.rootMounted {
		prefix = ""
	}
	return prefix + "/" + strings.Join(template, "/"),
		prefix + "/" + strings.Join(normalized, "/"), nil
}

func canonicalIDRoutePattern() string {
	return "[" + model.IDAlphabet + "]{" + strconv.Itoa(model.IDLength) + "}"
}

func providerIDRoutePattern() string {
	return "[a-z0-9][a-z0-9._-]{0,63}"
}
