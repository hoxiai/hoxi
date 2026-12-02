package shellpolicy

import "testing"

func TestSplitGlobPatternPrefix(t *testing.T) {
	for _, tc := range []struct {
		name       string
		raw        string
		wantPrefix string
		wantSuffix string
		wantOK     bool
	}{
		{
			name:       "sibling recursive glob",
			raw:        "../gopanel-pro/modules/alerts/**/*_test.go",
			wantPrefix: "../gopanel-pro/modules/alerts",
			wantSuffix: "**/*_test.go",
			wantOK:     true,
		},
		{
			name:       "multi-level parent prefix",
			raw:        "../../team/gopanel-pro/modules/*.go",
			wantPrefix: "../../team/gopanel-pro/modules",
			wantSuffix: "*.go",
			wantOK:     true,
		},
		{
			name:       "absolute unix prefix",
			raw:        "/Users/dev/code/gopanel-pro/modules/alerts/**/*_test.go",
			wantPrefix: "/Users/dev/code/gopanel-pro/modules/alerts",
			wantSuffix: "**/*_test.go",
			wantOK:     true,
		},
		{
			name:       "windows drive prefix",
			raw:        `C:\code\gopanel-pro\modules\alerts\**\*_test.go`,
			wantPrefix: "C:/code/gopanel-pro/modules/alerts",
			wantSuffix: "**/*_test.go",
			wantOK:     true,
		},
		{
			name:       "windows sibling prefix",
			raw:        `..\gopanel-pro\modules\alerts\**\*_test.go`,
			wantPrefix: "../gopanel-pro/modules/alerts",
			wantSuffix: "**/*_test.go",
			wantOK:     true,
		},
		{
			name:       "posix escaped wildcard stays in suffix",
			raw:        `../gopanel-pro/modules/foo\*bar.go`,
			wantPrefix: "../gopanel-pro/modules",
			wantSuffix: `foo\*bar.go`,
			wantOK:     true,
		},
		{
			name:       "posix leading escaped wildcard stays intact",
			raw:        `../gopanel-pro/modules/\*.go`,
			wantPrefix: "../gopanel-pro/modules",
			wantSuffix: `\*.go`,
			wantOK:     true,
		},
		{
			name:       "posix escaped backslash before wildcard stays in suffix",
			raw:        `../gopanel-pro/modules/a\\*.go`,
			wantPrefix: "../gopanel-pro/modules",
			wantSuffix: `a\\*.go`,
			wantOK:     true,
		},
		{
			name:       "trailing slash directory glob",
			raw:        "../gopanel-pro/modules/alerts/",
			wantPrefix: "../gopanel-pro/modules/alerts",
			wantSuffix: "**/*",
			wantOK:     true,
		},
		{
			name:       "literal file inside sibling",
			raw:        "../gopanel-pro/modules/alerts/rule_test.go",
			wantPrefix: "../gopanel-pro/modules/alerts",
			wantSuffix: "rule_test.go",
			wantOK:     true,
		},
		{
			name:       "json-quoted sibling glob",
			raw:        `"../gopanel-pro/modules/**/*_test.go"`,
			wantPrefix: "../gopanel-pro/modules",
			wantSuffix: "**/*_test.go",
			wantOK:     true,
		},
		{
			name:   "ordinary in-workspace glob stays unsplit",
			raw:    "internal/runner/**/*_test.go",
			wantOK: false,
		},
		{
			name:   "bare unix root rejected",
			raw:    "/*.go",
			wantOK: false,
		},
		{
			name:   "bare windows drive root rejected",
			raw:    "C:/*.go",
			wantOK: false,
		},
		{
			name:   "tilde home rejected",
			raw:    "~/code/gopanel-pro/**/*.go",
			wantOK: false,
		},
		{
			name:   "unc path rejected",
			raw:    "//server/share/dir/**/*.go",
			wantOK: false,
		},
		{
			name:   "mid-path dotdot after named segment rejected",
			raw:    "../gopanel-pro/modules/../../other/*.go",
			wantOK: false,
		},
		{
			name:   "absolute path with mid-path dotdot rejected",
			raw:    "/Users/dev/gopanel-pro/../.ssh/*",
			wantOK: false,
		},
		{
			name:   "relative link dotdot rejected",
			raw:    "link/../other/*.go",
			wantOK: false,
		},
		{
			name:   "newline rejected",
			raw:    "../gopanel-pro/modules\n/*.go",
			wantOK: false,
		},
		{
			name:   "malformed json quote rejected",
			raw:    `"../gopanel-pro/\xzz/*.go"`,
			wantOK: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix, suffix, ok := SplitGlobPatternPrefix(tc.raw)
			if ok != tc.wantOK {
				t.Fatalf("SplitGlobPatternPrefix(%q) ok = %v, want %v (prefix=%q suffix=%q)", tc.raw, ok, tc.wantOK, prefix, suffix)
			}
			if !ok {
				return
			}
			if prefix != tc.wantPrefix || suffix != tc.wantSuffix {
				t.Fatalf("SplitGlobPatternPrefix(%q) = (%q, %q), want (%q, %q)", tc.raw, prefix, suffix, tc.wantPrefix, tc.wantSuffix)
			}
		})
	}
}

func TestHasRiskySearchSelectorBraceHardening(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pattern string
		want    bool
	}{
		{"normal extensions", "**/*.{ts,tsx}", false},
		{"normal directory brace", "{src,internal}/**/*.go", false},
		{"nested safe brace", "src/{a,b}/**/*.{go,md}", false},
		{"env example safe", "*.{env.example,txt}", false},
		{"double dot in filename safe", "foo..bar.{go,txt}", false},
		{"brace parent traversal", "{modules,../secret}/*.go", true},
		{"brace absolute root", "{/etc/passwd,src}/*.go", true},
		{"brace second absolute root", "src/{ok,/etc/passwd}", true},
		{"brace tilde", "src/{ok,~/.ssh/id_rsa}", true},
		{"brace windows drive", "src/{ok,C:/Windows/System32}", true},
		{"brace secret dotfile", "src/{.env,ok}", true},
		{"dot-prefixed brace env", "**/.{env,txt}", true},
		{"dot-prefixed brace key ext", "**/*.{pem,txt}", true},
		{"unbalanced brace parent traversal", "{../secret", true},
		{"brace-boundary dotdot", ".{.,a}/.{.,a}/etc/passwd", true},
		{"brace-boundary reverse dotdot", "{.,a}./unregistered/**/*.go", true},
		{"brace-boundary windows drive", "{C,D}:/Windows/System32/*", true},
		{"nested brace secret", "**/.{a,{env,txt}}", true},
		{"split-prefix brace secret", "**/.e{nv,xample}", true},
		{"split-prefix brace key", "**/*.p{em,ng}", true},
		{"split-prefix brace ssh dir", "**/.s{sh,rc}/*", true},
		{"multi-segment brace sensitive dir", "**/.config/{gh,foo}/*", true},
		{"brace range expression", "**/.e{m..o}v", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := HasRiskySearchSelector("glob", map[string]interface{}{"pattern": tc.pattern})
			if got != tc.want {
				t.Fatalf("HasRiskySearchSelector(glob, %q) = %v, want %v", tc.pattern, got, tc.want)
			}
		})
	}
	if !HasRiskySearchSelector("glob", map[string]interface{}{"PATTERN": "../components"}) {
		t.Fatal("mixed-case PATTERN key must be inspected")
	}
}
