package codemode

import (
	"os"
	"strings"
)

func flockrLocalBaseURL() string {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8787"
	}
	return "http://127.0.0.1:" + port
}

var extraConnectors []ConnectorConfig

func BuiltinConnectors() []ConnectorConfig {
	flockrBase := flockrLocalBaseURL()
	return append([]ConnectorConfig{
		{
			Name:        "flockr",
			Kind:        "openapi",
			BaseURL:     flockrBase,
			SpecURL:     flockrBase + "/openapi.json",
			SpecFormat:  "openapi",
			Description: "Full Flockr control-plane API: agents, threads, chat, Swarm Boards, docs, skills, skill groups, integrations, git orgs/repos, projects, issues, decisions, OTel spans, and Infisical secrets sync.",
			Auth:        AuthConfig{Type: "none"},
			Builtin:     true,
		},
		{
			Name:        "exa",
			Kind:        "openapi",
			BaseURL:     "https://api.exa.ai",
			SpecURL:     "https://api.exa.ai/openapi.json",
			SpecFormat:  "openapi",
			Description: "Exa web search and page contents. Paths such as /search and /contents.",
			Auth:        AuthConfig{Type: "static", Headers: map[string]string{"x-api-key": "{{EXA_API_KEY}}"}},
			Builtin:     true,
		},
		{
			Name:        "smartlead",
			Kind:        "openapi",
			BaseURL:     "https://server.smartlead.ai",
			Origins:     []string{"https://smartdelivery.smartlead.ai"},
			SpecURL:     "bundled:smartlead",
			SpecFormat:  "openapi",
			Description: "Smartlead cold email: campaigns, leads, sequences, email accounts, warmup, analytics and SmartDelivery spam tests.",
			Auth:        AuthConfig{Type: "static", Query: map[string]string{"api_key": "{{SMARTLEAD_API_KEY}}"}},
			Builtin:     true,
		},
		{
			Name:        "creatorcrawl",
			Kind:        "openapi",
			BaseURL:     "https://api.creatorcrawl.com",
			SpecURL:     "https://api.creatorcrawl.com/openapi.json",
			SpecFormat:  "openapi",
			Description: "CreatorCrawl social scraping and transcripts.",
			Auth:        AuthConfig{Type: "static", Headers: map[string]string{"x-api-key": "{{CREATORCRAWL_API_KEY}}"}},
			Builtin:     true,
		},
		{
			Name:        "meta",
			Kind:        "openapi",
			BaseURL:     "https://graph.facebook.com",
			SpecURL:     "bundled:meta",
			SpecFormat:  "openapi",
			Description: "Meta Marketing and Graph API. Paths start with a version such as /v23.0.",
			Auth:        AuthConfig{Type: "static", Headers: map[string]string{"Authorization": "Bearer {{META_ACCESS_TOKEN}}"}},
			Builtin:     true,
		},
		{
			Name:        "twilio",
			Kind:        "openapi",
			BaseURL:     "https://api.twilio.com",
			SpecURL:     "https://raw.githubusercontent.com/twilio/twilio-oai/main/spec/json/twilio_api_v2010.json",
			SpecFormat:  "openapi",
			Description: "Twilio REST API. Paths start with /2010-04-01/Accounts/<sid>.",
			Auth:        AuthConfig{Type: "basic", Username: "{{TWILIO_API_KEY}}", Password: "{{TWILIO_API_SECRET}}"},
			Builtin:     true,
		},
		{
			Name:        "neon",
			Kind:        "openapi",
			BaseURL:     "https://console.neon.tech",
			SpecURL:     "https://neon.com/api_spec/release/v2.json",
			SpecFormat:  "openapi",
			Description: "Neon Postgres projects, branches and endpoints. Paths start with /api/v2. List projects with GET /api/v2/projects and query org_id, which is required; get it from GET /api/v2/users/me/organizations. Create a branch with POST /api/v2/projects/{project_id}/branches.",
			Auth:        AuthConfig{Type: "static", Headers: map[string]string{"Authorization": "Bearer {{NEON_API_KEY}}"}},
			Builtin:     true,
		},
		{
			Name:        "cloudflare",
			Kind:        "mcp",
			BaseURL:     "https://mcp.cloudflare.com/mcp",
			SpecFormat:  "mcp",
			Description: "The full Cloudflare API, including writes and deletes, behind its own search, execute and docs tools. Each takes code or a query as Cloudflare's server describes.",
			Auth:        AuthConfig{Type: "static", Headers: map[string]string{"Authorization": "Bearer {{CLOUDFLARE_API_TOKEN}}"}},
			Builtin:     true,
		},
		{
			Name:        "treg",
			Kind:        "mcp",
			BaseURL:     "https://treg.to/mcp/",
			SpecFormat:  "mcp",
			Description: "Pay-per-call catalog of 4,000+ data endpoints: SEO, social, enrichment, ads, media generation.",
			Auth:        AuthConfig{Type: "static", Headers: map[string]string{"Authorization": "Bearer {{TREG_TOKEN}}"}},
			Builtin:     true,
		},
		{
			Name:        "langfuse",
			Kind:        "mcp",
			BaseURL:     "https://us.cloud.langfuse.com/api/public/mcp",
			SpecFormat:  "mcp",
			Description: "Langfuse prompt management.",
			Auth:        AuthConfig{Type: "basic", Username: "{{LANGFUSE_PUBLIC_KEY}}", Password: "{{LANGFUSE_SECRET_KEY}}"},
			Builtin:     true,
		},
	}, extraConnectors...)
}
