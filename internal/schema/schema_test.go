package schema_test

import (
	"bytes"
	"sync"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/encoding/json"
	"cuelang.org/go/encoding/jsonschema"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/schema"
)

func loadV1(t *testing.T) (*cue.Context, cue.Value) {
	t.Helper()

	ctx := cuecontext.New()
	val, err := schema.V1(ctx)
	require.NoError(t, err)

	return ctx, val
}

func TestV1DefinitionsExist(t *testing.T) {
	_, val := loadV1(t)

	defs := []string{
		"ComposeSpec",
		"Chart",
		"Meta",
		"ExtensionMeta",
		"XTopLevel",
		"Octoctl",
		"XSecret",
		"XService",
		"Check",
		"HealthCheck",
		"Template",
	}

	for _, name := range defs {
		def := val.LookupPath(cue.MakePath(cue.Def(name)))
		require.True(t, def.Exists(), "definition #%s must exist", name)
		require.NoError(t, def.Err(), "definition #%s must not error", name)
	}
}

func TestComposeSpecValidation(t *testing.T) {
	ctx, val := loadV1(t)
	composeSpec := val.LookupPath(cue.MakePath(cue.Def("ComposeSpec")))

	valid := `
name: "my-stack"
services: {
	web: {
		image: "docker.io/library/nginx:1.27"
		restart: "always"
		ports: ["8080:80"]
		networks: ["app"]
		volumes: ["data:/var/www/html"]
		secrets: ["api_token"]
		healthcheck: {
			test: ["CMD", "true"]
			interval: "10s"
			retries: 3
		}
		"x-incus": {
			profiles: ["default"]
		}
	}
}
networks: app: {}
volumes: data: {}
secrets: api_token: file: "./secrets/api_token"
"x-custom": enabled: true
`
	res := composeSpec.Unify(ctx.CompileString(valid))
	require.NoError(t, res.Validate(cue.Concrete(true)))

	invalidCases := []struct {
		name string
		src  string
	}{
		{
			name: "rejects unknown top-level field",
			src:  `bogus: 123`,
		},
		{
			name: "rejects chart meta field on pure compose spec",
			src:  `meta: name: "penpot"`,
		},
		{
			name: "rejects chart values field on pure compose spec",
			src:  `values: foo: "bar"`,
		},
		{
			name: "rejects unknown service field",
			src: `
services: web: {
	image: "nginx"
	bogus: true
}
`,
		},
		{
			name: "rejects invalid restart type",
			src: `
services: web: {
	image: "nginx"
	restart: 42
}
`,
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			res := composeSpec.Unify(ctx.CompileString(tc.src))
			require.Error(t, res.Validate(cue.Concrete(true)))
		})
	}
}

func TestChartValidation(t *testing.T) {
	ctx, val := loadV1(t)
	chartDef := val.LookupPath(cue.MakePath(cue.Def("Chart")))

	penpotChart := `
meta: {
	name:        "penpot"
	appVersion:  "2.5.4"
	description: "Design and prototyping platform"
	maintainers: ["jochumdev"]
	extensions: {
		collabora: {
			description: "Collabora Online"
			default:     true
		}
		"web/drawio": {
			description: "Draw.io web extension"
		}
	}
}
values: {
	public_uri: string & =~"^https?://"
	smtp: {
		host: string
		port: *587 | int & >0 & <=65535
	}
}
secrets: {
	penpot_secret_key: {
		file: *"./secrets/penpot_secret_key" | string
		"x-octocompose": generate: "urlsafe:64"
	}
	smtp_password: {
		file: *"./secrets/smtp_password" | string
		"x-octocompose": {
			prompt:        "SMTP password"
			"pref-method": "vault"
			"vault-path":  "secret/data/penpot/smtp_password"
		}
	}
}
services: {
	backend: {
		image:   *"docker.io/penpotapp/backend:2.5.4" | string
		restart: *"always" | string
		secrets: ["penpot_secret_key", "smtp_password"]
		environment: {
			PENPOT_PUBLIC_URI: values.public_uri
			PENPOT_SMTP_HOST:  values.smtp.host
			PENPOT_SMTP_PORT:  "\(values.smtp.port)"
		}
		"x-incus": profiles: ["default"]
		"x-octocompose": {
			validate: [{
				tool: "open-tcp-port"
				args: ["8080"]
				operators: ["incus", "docker"]
			}]
			health: [{
				tool:     "http"
				args:     ["http://127.0.0.1:8080/health"]
				retries:  5
				interval: "10s"
			}]
			templates: "/etc/penpot/config.toml": {
				content: "secret = {{secret:penpot_secret_key}}"
				mode:    "0400"
			}
			"registry-rewrite": false
		}
	}
}
`
	userConfig := `
name: "my-penpot"
values: {
	public_uri: "https://penpot.example.com"
	smtp: host: "mail.example.com"
}
`
	unified := chartDef.Unify(ctx.CompileString(penpotChart)).Unify(ctx.CompileString(userConfig))
	require.NoError(t, unified.Validate(cue.Concrete(true)))

	// Standalone and chart-backed compose.yaml with top-level x-octocompose block.
	standalone := `
name: "standalone"
"x-octocompose": {
	charts: [{
		chart: "github.com/octocompose/charts/apps/penpot"
		extensions: ["collabora", "web/drawio"]
		values: public_uri: "https://penpot.example.com"
	}]
	octoctl: {
		operator: "incus"
		registries: rewrite: "docker.io": "harbor.example.com/dockerhub"
		repos: rewrite: "github.com/octocompose/charts": "git.internal/charts.git"
		age: {
			recipients: ["age1example"]
			identities: ["/path/to/identities.txt"]
		}
	}
}
services: app: image: "nginx:1.27"
`
	require.NoError(t, chartDef.Unify(ctx.CompileString(standalone)).Validate(cue.Concrete(true)))

	// Lifecycle steps are one shape for every phase, declared by charts and
	// deployments alike.
	withLifecycle := `
name: "phased"
"x-octocompose": {
	lifecycle: {
		steps: {
			migrate: {
				image:   "busybox:1.36"
				volumes: ["data:/data"]
				command: ["sh", "-c", "migrate"]
				environment: ["A=1"]
				secrets: ["s3cret"]
				networks: ["default"]
				depends_on: ["db"]
			}
			zone: {
				service: "app"
				command: ["sh", "-c", "zone create"]
			}
		}
		run: {
			"post-upgrade": ["migrate"]
			test:           ["zone"]
		}
	}
	skip: ["zone"]
}
services: app: image: "nginx:1.27"
`
	require.NoError(t, chartDef.Unify(ctx.CompileString(withLifecycle)).Validate(cue.Concrete(true)))

	// A chart declares its phases at its own top level, not in the
	// deployment's x-octocompose block.
	chartLifecycle := `
meta: name: "phased-chart"
lifecycle: {
	steps: migrate: {
		image:   "busybox:1.36"
		volumes: ["data:/data"]
		command: ["sh", "-c", "migrate"]
	}
	run: "post-upgrade": ["migrate"]
}
services: app: image: "nginx:1.27"
volumes: data: {}
`
	require.NoError(t, chartDef.Unify(ctx.CompileString(chartLifecycle)).Validate(cue.Concrete(true)))

	// A step gates on render-time predicates via when.
	stepWhen := `
meta: name: "when-chart"
lifecycle: {
	steps: {
		migrate: {
			image:   "busybox:1.36"
			volumes: ["data:/data"]
			command: ["sh", "-c", "migrate"]
			when: ["major-upgrade", "manual"]
		}
		zone: {
			service: "app"
			command: ["sh", "-c", "zone create"]
			when: ["minor-upgrade"]
		}
		always: {
			image:   "busybox:1.36"
			volumes: ["data:/data"]
			command: ["true"]
		}
	}
	run: "pre-upgrade": ["migrate", "zone", "always"]
}
services: app: image: "nginx:1.27"
volumes: data: {}
`
	require.NoError(t, chartDef.Unify(ctx.CompileString(stepWhen)).Validate(cue.Concrete(true)))

	// Missing required value fails concrete validation.
	incomplete := chartDef.Unify(ctx.CompileString(penpotChart))
	require.Error(t, incomplete.Validate(cue.Concrete(true)))

	invalidCases := []struct {
		name string
		src  string
	}{
		{
			name: "rejects unknown top-level field",
			src:  `bogus: 123`,
		},
		{
			name: "rejects invalid meta name",
			src:  `meta: name: "Bad_Name"`,
		},
		{
			name: "rejects unknown field in meta extension",
			src:  `meta: { name: "penpot", extensions: collabora: bogus: true }`,
		},
		{
			name: "rejects non-bool default in meta extension",
			src:  `meta: { name: "penpot", extensions: collabora: default: "yes" }`,
		},
		{
			name: "rejects an unknown lifecycle phase",
			src:  `"x-octocompose": lifecycle: run: "pre-deploy": ["migrate"]`,
		},
		{
			name: "rejects a step without a command",
			src:  `"x-octocompose": lifecycle: steps: migrate: {image: "busybox:1.36", volumes: ["data:/data"]}`,
		},
		{
			name: "rejects an unknown step field",
			src:  `"x-octocompose": lifecycle: steps: migrate: {image: "busybox:1.36", volumes: ["data:/data"], command: ["true"], retries: 3}`,
		},
		{
			name: "rejects an unknown when predicate",
			src:  `"x-octocompose": lifecycle: steps: migrate: {image: "busybox:1.36", volumes: ["data:/data"], command: ["true"], when: ["patch-upgrade"]}`,
		},
		{
			name: "rejects a non-list when",
			src:  `"x-octocompose": lifecycle: steps: migrate: {image: "busybox:1.36", volumes: ["data:/data"], command: ["true"], when: "major-upgrade"}`,
		},
		{
			name: "rejects a non-string when entry",
			src:  `"x-octocompose": lifecycle: steps: migrate: {image: "busybox:1.36", volumes: ["data:/data"], command: ["true"], when: [42]}`,
		},
		{
			name: "rejects non-string chart in a charts entry",
			src:  `"x-octocompose": charts: [{chart: 123}]`,
		},
		{
			name: "rejects empty charts list",
			src:  `"x-octocompose": charts: []`,
		},
		{
			name: "rejects charts entry without chart",
			src:  `"x-octocompose": charts: [{values: {port: 8080}}]`,
		},
		{
			name: "rejects non-string extension in a charts entry",
			src:  `"x-octocompose": charts: [{chart: "x", extensions: ["collabora", 42]}]`,
		},
		{
			name: "rejects unsupported operator in top-level x-octocompose.octoctl",
			src:  `"x-octocompose": octoctl: operator: "kubernetes"`,
		},
		{
			name: "rejects unknown field in top-level x-octocompose",
			src:  `"x-octocompose": bogus: true`,
		},
		{
			name: "rejects unknown field in top-level x-octocompose.octoctl",
			src:  `"x-octocompose": octoctl: bogus: true`,
		},
		{
			name: "rejects invalid secret generate spec",
			src:  `secrets: db: { file: "./s", "x-octocompose": generate: "invalid" }`,
		},
		{
			name: "rejects invalid secret pref-method",
			src:  `secrets: db: { file: "./s", "x-octocompose": "pref-method": "aws" }`,
		},
		{
			name: "rejects unknown field in secret x-octocompose",
			src:  `secrets: db: { file: "./s", "x-octocompose": bogus: true }`,
		},
		{
			name: "rejects init in service x-octocompose",
			src:  `services: app: { image: "nginx", "x-octocompose": init: [{ tool: "exec" }] }`,
		},
		{
			name: "rejects non-positive health retries",
			src:  `services: app: { image: "nginx", "x-octocompose": health: [{ tool: "tcp", retries: 0 }] }`,
		},
		{
			name: "rejects invalid template file mode",
			src:  `services: app: { image: "nginx", "x-octocompose": templates: "/etc/a": { content: "x", mode: "9999" } }`,
		},
		{
			name: "rejects unknown field in service x-octocompose",
			src:  `services: app: { image: "nginx", "x-octocompose": bogus: true }`,
		},
		{
			name: "rejects invalid service name",
			src:  `services: "bad name!": image: "nginx"`,
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			res := chartDef.Unify(ctx.CompileString(tc.src))
			require.Error(t, res.Validate(cue.Concrete(true)))
		})
	}
}

func TestComposeCueMatchesJSONSchema(t *testing.T) {
	jsonData, err := schema.V1FS.ReadFile("v1/compose-spec.json")
	require.NoError(t, err)

	committed, err := schema.V1FS.ReadFile("v1/compose.cue")
	require.NoError(t, err)

	expr, err := json.Extract("compose-spec.json", jsonData)
	require.NoError(t, err)

	ctx := cuecontext.New()
	schemaVal := ctx.BuildExpr(expr)
	require.NoError(t, schemaVal.Err())

	file, err := jsonschema.Extract(schemaVal, &jsonschema.Config{
		PkgName: "v1",
		Roots:   []string{"#"},
		MapRef: func(loc jsonschema.SchemaLoc) (string, cue.Path, error) {
			if loc.IsLocal && len(loc.Path.Selectors()) == 0 {
				return "", cue.MakePath(cue.Def("ComposeSpec")), nil
			}
			return jsonschema.DefaultMapRef(loc)
		},
	})
	require.NoError(t, err)

	formatted, err := format.Node(file)
	require.NoError(t, err)

	var expected bytes.Buffer
	expected.WriteString("// Code generated from compose-spec.json by gen.go; DO NOT EDIT.\n\n")
	expected.Write(formatted)

	require.Equal(t, expected.String(), string(committed), "run `go generate ./schema` to update schema/v1/compose.cue")
}

func TestSchemaDefaults(t *testing.T) {
	ctx, val := loadV1(t)

	xSecret := val.LookupPath(cue.MakePath(cue.Def("XSecret"))).Unify(ctx.CompileString(`{}`))
	pref, err := xSecret.LookupPath(cue.MakePath(cue.Str("pref-method").Optional())).String()
	require.NoError(t, err)
	require.Equal(t, "age", pref)

	healthCheck := val.LookupPath(cue.MakePath(cue.Def("HealthCheck"))).Unify(ctx.CompileString(`{tool: "tcp"}`))
	retries, err := healthCheck.LookupPath(cue.MakePath(cue.Str("retries").Optional())).Int64()
	require.NoError(t, err)
	require.Equal(t, int64(3), retries)
	interval, err := healthCheck.LookupPath(cue.MakePath(cue.Str("interval").Optional())).String()
	require.NoError(t, err)
	require.Equal(t, "5s", interval)

	tmpl := val.LookupPath(cue.MakePath(cue.Def("Template"))).Unify(ctx.CompileString(`{content: "k=v"}`))
	mode, err := tmpl.LookupPath(cue.MakePath(cue.Str("mode").Optional())).String()
	require.NoError(t, err)
	require.Equal(t, "0400", mode)

	xSvc := val.LookupPath(cue.MakePath(cue.Def("XService"))).Unify(ctx.CompileString(`{}`))
	rw, err := xSvc.LookupPath(cue.MakePath(cue.Str("registry-rewrite").Optional())).Bool()
	require.NoError(t, err)
	require.True(t, rw)

	extMeta := val.LookupPath(cue.MakePath(cue.Def("ExtensionMeta"))).Unify(ctx.CompileString(`{}`))
	extDefault, err := extMeta.LookupPath(cue.MakePath(cue.Str("default").Optional())).Bool()
	require.NoError(t, err)
	require.False(t, extDefault)
}

func TestV1Concurrent(t *testing.T) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := cuecontext.New()
			val, err := schema.V1(ctx)
			require.NoError(t, err)
			require.True(t, val.LookupPath(cue.MakePath(cue.Def("Chart"))).Exists())
		}()
	}
	wg.Wait()
}
