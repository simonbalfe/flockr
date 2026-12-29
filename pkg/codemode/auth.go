package codemode

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

type SecretResolver func(name string) string

type AuthConfig struct {
	Type      string            `json:"type"`
	Headers   map[string]string `json:"headers,omitempty"`
	Query     map[string]string `json:"query,omitempty"`
	Username  string            `json:"username,omitempty"`
	Password  string            `json:"password,omitempty"`
	Name      string            `json:"name,omitempty"`
	SecretRef string            `json:"secret_ref,omitempty"`
}

var (
	placeholderRe        = regexp.MustCompile(`\{\{([A-Z][A-Z0-9_]*)\}\}`)
	leadingPlaceholderRe = regexp.MustCompile(`^\{\{[A-Z][A-Z0-9_]*\}\}`)
)

type authScheme struct {
	Required []string
	Optional []string
	Headers  func(SecretResolver, map[string]string) (map[string]string, error)
}

var extraAuthSchemes = map[string]authScheme{}

func ParseAuthJSON(raw []byte, legacySecretName string) AuthConfig {
	var cfg AuthConfig
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cfg)
	}
	return NormalizeAuth(cfg, legacySecretName)
}

func NormalizeAuth(in AuthConfig, legacySecretName string) AuthConfig {
	t := strings.ToLower(strings.TrimSpace(in.Type))
	if _, ok := extraAuthSchemes[t]; ok {
		return AuthConfig{Type: t}
	}
	switch t {
	case "none":
		return AuthConfig{Type: t}
	case "static":
		return AuthConfig{
			Type:    "static",
			Headers: cloneStringMap(in.Headers),
			Query:   cloneStringMap(in.Query),
		}
	case "basic":
		user := in.Username
		if user == "" {
			user = in.Name
		}
		pass := in.Password
		if pass == "" && in.SecretRef != "" {
			pass = "{{" + strings.TrimSpace(in.SecretRef) + "}}"
		}
		return AuthConfig{Type: "basic", Username: user, Password: pass}
	case "bearer":
		ref := strings.TrimSpace(in.SecretRef)
		if ref == "" {
			ref = strings.TrimSpace(legacySecretName)
		}
		if ref == "" {
			return AuthConfig{Type: "none"}
		}
		return AuthConfig{
			Type:    "static",
			Headers: map[string]string{"Authorization": "Bearer {{" + ref + "}}"},
		}
	case "header":
		hdr := strings.TrimSpace(in.Name)
		ref := strings.TrimSpace(in.SecretRef)
		if hdr == "" || ref == "" {
			return AuthConfig{Type: "none"}
		}
		return AuthConfig{
			Type:    "static",
			Headers: map[string]string{hdr: "{{" + ref + "}}"},
		}
	case "query":
		param := strings.TrimSpace(in.Name)
		ref := strings.TrimSpace(in.SecretRef)
		if param == "" || ref == "" {
			return AuthConfig{Type: "none"}
		}
		return AuthConfig{
			Type:  "static",
			Query: map[string]string{param: "{{" + ref + "}}"},
		}
	default:
		return legacySecretAuth(legacySecretName)
	}
}

func legacySecretAuth(secretSpec string) AuthConfig {
	spec := strings.TrimSpace(secretSpec)
	if spec == "" {
		return AuthConfig{Type: "none"}
	}
	if strings.Contains(spec, "=") {
		headers := make(map[string]string)
		for _, pair := range strings.Split(spec, ",") {
			k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				headers[k] = "{{" + v + "}}"
			}
		}
		if len(headers) > 0 {
			return AuthConfig{Type: "static", Headers: headers}
		}
		return AuthConfig{Type: "none"}
	}
	return AuthConfig{
		Type:    "static",
		Headers: map[string]string{"Authorization": "Bearer {{" + spec + "}}"},
	}
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func ExtractPlaceholders(tmpl string) []string {
	matches := placeholderRe.FindAllStringSubmatch(tmpl, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

func IsTemplated(tmpl string) bool {
	return placeholderRe.MatchString(tmpl)
}

func IsTemplatedHTTPURL(tmpl string) bool {
	if leadingPlaceholderRe.MatchString(tmpl) {
		return true
	}
	replaced := placeholderRe.ReplaceAllString(tmpl, "placeholder")
	u, err := url.Parse(replaced)
	if err != nil {
		return false
	}
	return (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func FillTemplate(tmpl string, resolve SecretResolver) (string, error) {
	if !placeholderRe.MatchString(tmpl) {
		return tmpl, nil
	}
	var missing []string
	out := placeholderRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		sub := placeholderRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		name := sub[1]
		val := ""
		if resolve != nil {
			val = strings.TrimSpace(resolve(name))
		}
		if val == "" {
			missing = append(missing, name)
			return ""
		}
		return val
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("missing secret(s): %s", strings.Join(missing, ", "))
	}
	return out, nil
}

func RequiredSecrets(cfg ConnectorConfig) (required []string, optional []string) {
	seen := make(map[string]bool)
	add := func(s string) {
		for _, name := range ExtractPlaceholders(s) {
			if !seen[name] {
				seen[name] = true
				required = append(required, name)
			}
		}
	}
	add(cfg.EffectiveBaseURL())
	add(cfg.SpecURL)
	for _, o := range cfg.Origins {
		add(o)
	}
	auth := NormalizeAuth(cfg.Auth, cfg.SecretName)
	switch auth.Type {
	case "static":
		for _, v := range auth.Headers {
			add(v)
		}
		for _, v := range auth.Query {
			add(v)
		}
	case "basic":
		add(auth.Username)
		add(auth.Password)
	}
	if scheme, ok := extraAuthSchemes[auth.Type]; ok {
		for _, name := range scheme.Required {
			if !seen[name] {
				seen[name] = true
				required = append(required, name)
			}
		}
		optional = append(optional, scheme.Optional...)
	}
	sort.Strings(required)
	sort.Strings(optional)
	return required, optional
}

func MissingSecrets(cfg ConnectorConfig, resolve SecretResolver) []string {
	req, _ := RequiredSecrets(cfg)
	var missing []string
	for _, name := range req {
		val := ""
		if resolve != nil {
			val = strings.TrimSpace(resolve(name))
		}
		if val == "" {
			missing = append(missing, name)
		}
	}
	return missing
}

func ResolveAuthHeaders(auth AuthConfig, resolve SecretResolver, query map[string]string) (map[string]string, error) {
	if scheme, ok := extraAuthSchemes[auth.Type]; ok {
		return scheme.Headers(resolve, query)
	}
	switch auth.Type {
	case "", "none":
		return map[string]string{}, nil
	case "static":
		out := make(map[string]string, len(auth.Headers))
		for k, v := range auth.Headers {
			filled, err := FillTemplate(v, resolve)
			if err != nil {
				return nil, err
			}
			out[k] = filled
		}
		return out, nil
	case "basic":
		user, err := FillTemplate(auth.Username, resolve)
		if err != nil {
			return nil, err
		}
		pass, err := FillTemplate(auth.Password, resolve)
		if err != nil {
			return nil, err
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		return map[string]string{"Authorization": "Basic " + encoded}, nil
	default:
		return map[string]string{}, nil
	}
}

func ResolveAuthQuery(auth AuthConfig, resolve SecretResolver) (map[string]string, error) {
	if auth.Type != "static" || len(auth.Query) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(auth.Query))
	for k, v := range auth.Query {
		filled, err := FillTemplate(v, resolve)
		if err != nil {
			return nil, err
		}
		out[k] = filled
	}
	return out, nil
}
