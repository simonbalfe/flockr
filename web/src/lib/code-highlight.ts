import { createHighlighterCoreSync, type HighlighterCore, type LanguageInput } from "shiki/core";
import { createJavaScriptRegexEngine } from "shiki/engine/javascript";
import githubDarkDefault from "shiki/themes/github-dark-default.mjs";
import githubLightDefault from "shiki/themes/github-light-default.mjs";
import type { CodeHighlighterPlugin, HighlightResult, HighlightToken } from "streamdown/core";

const LIGHT_THEME = "github-light-default";
const DARK_THEME = "github-dark-default";
const MAX_HIGHLIGHT_CHARS = 200_000;
const MAX_HIGHLIGHT_LINES = 5_000;
const MAX_CACHE_ENTRIES = 250;
const MAX_CACHEABLE_CHARS = 80_000;

const LANG_LOADERS: Record<string, () => Promise<LanguageInput>> = {
  typescript: () => import("shiki/langs/typescript.mjs"),
  tsx: () => import("shiki/langs/tsx.mjs"),
  javascript: () => import("shiki/langs/javascript.mjs"),
  jsx: () => import("shiki/langs/jsx.mjs"),
  go: () => import("shiki/langs/go.mjs"),
  python: () => import("shiki/langs/python.mjs"),
  rust: () => import("shiki/langs/rust.mjs"),
  bash: () => import("shiki/langs/bash.mjs"),
  sql: () => import("shiki/langs/sql.mjs"),
  json: () => import("shiki/langs/json.mjs"),
  jsonc: () => import("shiki/langs/jsonc.mjs"),
  yaml: () => import("shiki/langs/yaml.mjs"),
  toml: () => import("shiki/langs/toml.mjs"),
  html: () => import("shiki/langs/html.mjs"),
  xml: () => import("shiki/langs/xml.mjs"),
  css: () => import("shiki/langs/css.mjs"),
  scss: () => import("shiki/langs/scss.mjs"),
  markdown: () => import("shiki/langs/markdown.mjs"),
  mdx: () => import("shiki/langs/mdx.mjs"),
  diff: () => import("shiki/langs/diff.mjs"),
  dockerfile: () => import("shiki/langs/dockerfile.mjs"),
  makefile: () => import("shiki/langs/makefile.mjs"),
  c: () => import("shiki/langs/c.mjs"),
  cpp: () => import("shiki/langs/cpp.mjs"),
  java: () => import("shiki/langs/java.mjs"),
  ruby: () => import("shiki/langs/ruby.mjs"),
  php: () => import("shiki/langs/php.mjs"),
  swift: () => import("shiki/langs/swift.mjs"),
  kotlin: () => import("shiki/langs/kotlin.mjs"),
  graphql: () => import("shiki/langs/graphql.mjs"),
  hcl: () => import("shiki/langs/hcl.mjs"),
  terraform: () => import("shiki/langs/terraform.mjs"),
  ini: () => import("shiki/langs/ini.mjs"),
  dotenv: () => import("shiki/langs/dotenv.mjs"),
  prisma: () => import("shiki/langs/prisma.mjs"),
  svelte: () => import("shiki/langs/svelte.mjs"),
  vue: () => import("shiki/langs/vue.mjs"),
  zig: () => import("shiki/langs/zig.mjs"),
  lua: () => import("shiki/langs/lua.mjs"),
  protobuf: () => import("shiki/langs/protobuf.mjs"),
  nix: () => import("shiki/langs/nix.mjs"),
};

const LANG_ALIASES: Record<string, string> = {
  ts: "typescript",
  mts: "typescript",
  cts: "typescript",
  js: "javascript",
  mjs: "javascript",
  cjs: "javascript",
  golang: "go",
  py: "python",
  python3: "python",
  rs: "rust",
  sh: "bash",
  shell: "bash",
  shellscript: "bash",
  zsh: "bash",
  console: "bash",
  yml: "yaml",
  htm: "html",
  svg: "xml",
  plist: "xml",
  md: "markdown",
  patch: "diff",
  docker: "dockerfile",
  make: "makefile",
  mk: "makefile",
  h: "c",
  cc: "cpp",
  cxx: "cpp",
  hpp: "cpp",
  "c++": "cpp",
  rb: "ruby",
  kt: "kotlin",
  kts: "kotlin",
  gql: "graphql",
  tf: "terraform",
  tfvars: "terraform",
  cfg: "ini",
  conf: "ini",
  properties: "ini",
  env: "dotenv",
  proto: "protobuf",
};

const BASENAME_LANGS: Record<string, string> = {
  dockerfile: "dockerfile",
  makefile: "makefile",
  gnumakefile: "makefile",
  ".bashrc": "bash",
  ".zshrc": "bash",
  ".profile": "bash",
  ".bash_profile": "bash",
  ".env": "dotenv",
  ".gitignore": "ini",
  ".dockerignore": "ini",
  ".editorconfig": "ini",
  "go.mod": "go",
  "cargo.toml": "toml",
  "cargo.lock": "toml",
};

const DISPLAY_LABELS: Record<string, string> = {
  typescript: "TypeScript",
  tsx: "TSX",
  javascript: "JavaScript",
  jsx: "JSX",
  go: "Go",
  python: "Python",
  rust: "Rust",
  bash: "Shell",
  sql: "SQL",
  json: "JSON",
  jsonc: "JSONC",
  yaml: "YAML",
  toml: "TOML",
  html: "HTML",
  xml: "XML",
  css: "CSS",
  scss: "SCSS",
  markdown: "Markdown",
  mdx: "MDX",
  diff: "Diff",
  dockerfile: "Dockerfile",
  makefile: "Makefile",
  c: "C",
  cpp: "C++",
  java: "Java",
  ruby: "Ruby",
  php: "PHP",
  swift: "Swift",
  kotlin: "Kotlin",
  graphql: "GraphQL",
  hcl: "HCL",
  terraform: "Terraform",
  ini: "INI",
  dotenv: "Env",
  prisma: "Prisma",
  svelte: "Svelte",
  vue: "Vue",
  zig: "Zig",
  lua: "Lua",
  protobuf: "Protobuf",
  nix: "Nix",
};

export const SUPPORTED_LANGUAGES = Object.keys(LANG_LOADERS);

let highlighterInstance: HighlighterCore | null = null;
const loadingLangs = new Map<string, Promise<boolean>>();
const tokenCache = new Map<string, HighlightResult>();

function getHighlighter(): HighlighterCore {
  if (!highlighterInstance) {
    highlighterInstance = createHighlighterCoreSync({
      themes: [githubLightDefault, githubDarkDefault],
      langs: [],
      engine: createJavaScriptRegexEngine({ forgiving: true }),
    });
  }
  return highlighterInstance;
}

export function resolveLanguage(input?: string | null): string | null {
  if (!input) return null;
  const cleaned = input.trim().toLowerCase().split(/\s+/)[0]?.replace(/^language-/, "") ?? "";
  if (!cleaned) return null;
  const canonical = LANG_ALIASES[cleaned] ?? cleaned;
  return canonical in LANG_LOADERS ? canonical : null;
}

export function languageFromPath(filePath: string): string | null {
  const base = filePath.split("/").pop()?.toLowerCase() ?? "";
  if (!base) return null;
  if (base in BASENAME_LANGS) return BASENAME_LANGS[base];
  if (base.startsWith("dockerfile.")) return "dockerfile";
  if (base.startsWith(".env.")) return "dotenv";
  const dot = base.lastIndexOf(".");
  if (dot <= 0 || dot === base.length - 1) return null;
  return resolveLanguage(base.slice(dot + 1));
}

export function languageLabel(lang: string | null): string {
  if (!lang) return "";
  return DISPLAY_LABELS[lang] ?? lang;
}

export function createPlainResult(code: string): HighlightResult {
  const lines = code.split("\n");
  return {
    bg: "#fafafa",
    fg: "#1f2328",
    rootStyle: "--shiki-dark-bg:#141418;--shiki-dark:#f0f6fc",
    tokens: lines.map((line) => (line ? [{ content: line }] : [])),
  };
}

function normalizeResult(tokens: HighlightToken[][]): HighlightResult {
  return {
    bg: "#fafafa",
    fg: "#1f2328",
    rootStyle: "--shiki-dark-bg:#141418;--shiki-dark:#f0f6fc",
    tokens,
  };
}

function cacheSet(key: string, value: HighlightResult): void {
  if (tokenCache.size >= MAX_CACHE_ENTRIES) {
    const oldest = tokenCache.keys().next().value;
    if (oldest !== undefined) tokenCache.delete(oldest);
  }
  tokenCache.set(key, value);
}

function tooLarge(code: string): boolean {
  if (code.length > MAX_HIGHLIGHT_CHARS) return true;
  let lines = 1;
  for (let i = 0; i < code.length; i++) {
    if (code.charCodeAt(i) === 10 && ++lines > MAX_HIGHLIGHT_LINES) return true;
  }
  return false;
}

export function highlightCodeSync(
  code: string,
  lang: string | null,
  skipCache = false
): HighlightResult | null {
  if (!lang || tooLarge(code)) return createPlainResult(code);
  const cacheKey = `${lang}\0${code}`;
  if (!skipCache) {
    const cached = tokenCache.get(cacheKey);
    if (cached) {
      tokenCache.delete(cacheKey);
      tokenCache.set(cacheKey, cached);
      return cached;
    }
  }
  const h = getHighlighter();
  if (!h.getLoadedLanguages().includes(lang)) return null;
  try {
    const res = h.codeToTokens(code, {
      lang,
      themes: { light: LIGHT_THEME, dark: DARK_THEME },
    });
    const normalized = normalizeResult(res.tokens);
    if (!skipCache && code.length <= MAX_CACHEABLE_CHARS) {
      cacheSet(cacheKey, normalized);
    }
    return normalized;
  } catch {
    return createPlainResult(code);
  }
}

export async function ensureLanguageLoaded(lang: string): Promise<boolean> {
  const h = getHighlighter();
  if (h.getLoadedLanguages().includes(lang)) return true;
  const loader = LANG_LOADERS[lang];
  if (!loader) return false;
  let pending = loadingLangs.get(lang);
  if (!pending) {
    pending = loader()
      .then((mod) => h.loadLanguage(mod))
      .then(() => true)
      .catch(() => false);
    loadingLangs.set(lang, pending);
  }
  return pending;
}

export async function highlightCodeAsync(
  code: string,
  lang: string | null,
  skipCache = false
): Promise<HighlightResult> {
  const immediate = highlightCodeSync(code, lang, skipCache);
  if (immediate) return immediate;
  if (!lang) return createPlainResult(code);
  const loaded = await ensureLanguageLoaded(lang);
  if (!loaded) return createPlainResult(code);
  return highlightCodeSync(code, lang, skipCache) ?? createPlainResult(code);
}

export const streamdownCodePlugin: CodeHighlighterPlugin = {
  name: "shiki",
  type: "code-highlighter",
  getSupportedLanguages: () => [...SUPPORTED_LANGUAGES, ...Object.keys(LANG_ALIASES)],
  getThemes: () => [LIGHT_THEME, DARK_THEME],
  supportsLanguage: (language) => resolveLanguage(language) !== null,
  highlight: (options, callback) => {
    const lang = resolveLanguage(options.language);
    if (!lang) return createPlainResult(options.code);
    const skipCache = Boolean(options.isIncomplete);
    const sync = highlightCodeSync(options.code, lang, skipCache);
    if (sync) return sync;
    if (callback) {
      void highlightCodeAsync(options.code, lang, skipCache).then(callback);
    }
    return null;
  },
};
