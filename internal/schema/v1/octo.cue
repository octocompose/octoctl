package v1

// #ExtensionMeta describes an optional chart extension in chart.cue.
#ExtensionMeta: {
	description?: string
	default?:     *false | bool
}

// #Meta describes a chart package inside chart.cue.
#Meta: {
	name:         string & =~"^[a-z0-9][a-z0-9-]*$"
	description?: string
	appVersion?:  string
	maintainers?: [...string]
	extensions?: [string]: #ExtensionMeta
}

// #ChartInstance names one chart and its parameter values.
#ChartInstance: {
	chart:       string
	extensions?: [...string]
	values?:     {...}
}

// #Step is one lifecycle step: a one-shot container the deployment runs.
#Step: {
	// image and volumes are required. service supplies both from a project
	// service instead, so a step declares one of the two.
	image?:   string
	volumes?: [...string]
	service?:     string
	command!:     [...string]
	entrypoint?:  [...string]
	user?:        string
	working_dir?: string
	environment?: #list_or_dict
	secrets?:     [...string]
	// networks joins the project's networks explicitly; a step that reaches a
	// service by name needs it.
	networks?: [...string]
	// depends_on names project services, never steps.
	depends_on?: _
	// when lists the predicates that let this step run, evaluated at render
	// time. Absent: runs whenever its phase runs. Present: runs when any
	// listed predicate is true.
	when?: [...("major-upgrade" | "minor-upgrade" | "manual")]
}

// #Lifecycle is the phase declaration shared by charts and deployments.
#Lifecycle: {
	// steps defines each step once, keyed by name. A chart's step is addressed
	// <chart>/<name> outside the chart that declares it.
	steps?: [string]: #Step
	// run names the phases, and orders the step names each one runs.
	run?: {
		"pre-install"?:   [...string]
		"post-install"?:  [...string]
		"pre-upgrade"?:   [...string]
		"post-upgrade"?:  [...string]
		"pre-rollback"?:  [...string]
		"post-rollback"?: [...string]
		"pre-delete"?:    [...string]
		"post-delete"?:   [...string]
		"test"?:          [...string]
	}
}

// #Octoctl holds octoctl runtime configuration (global ~/.config/octocompose/config.yaml and per-deployment x-octocompose.octoctl).
#Octoctl: {
	operator?: "incus" | "podman" | "docker"
	backup?:   *"auto" | "off"
	registries?: {
		rewrite?: [string]: string
	}
	repos?: {
		rewrite?: [string]: string
	}
	age?: {
		recipients?: [...string]
		identities?: [...string]
	}
	features?: [string]: {
		incus?:    [string]: #FeatureContext
		podman?:  [string]: #FeatureContext
		docker?:  [string]: #FeatureContext
	}
	// extensions names the runtime extensions the rendering octoctl was built
	// with. A chart fills it from octoctl and reads it; a user cannot set it.
	extensions?: [...string]
}

// #Diagnostics is the model a chart gives back beside its compose output.
// Evaluated with the user's values unified in, so interpolation of values.*
// works. errors fails the render; refuses maps an operator name to the
// reason the chart refuses it; the other three severities print.
#Diagnostics: {
	errors?:       [...string]
	warnings?:     [...string]
	deprecations?: [...string]
	info?:         [...string]
	refuses?:      ["incus" | "podman" | "docker"]: string
}

// #XTopLevel defines the top-level x-octocompose block in compose.yaml / docker-compose.yaml / compose.cue.
#XTopLevel: {
	charts?:    [#ChartInstance, ...#ChartInstance]
	octoctl?:   #Octoctl
	lifecycle?: #Lifecycle
	// skip drops declared steps by address; a deployment lists what it does not
	// want to run on this target.
	skip?: [...string]
}

// #FeatureContext is an open struct: each feature carries its own arbitrary
// values per operator+context. The conventional `targets` key holds label
// prefix -> target payload for the templated feature.
#FeatureContext: {
	[string]: _
}

// #XSecret extends a Compose top-level secret entry under secrets.<name>.x-octocompose.
#XSecret: {
	generate?:      =~"^(urlsafe|password|hex):[0-9]+$"
	prompt?:        bool | string
	"pref-method"?: *"age" | "vault"
	"vault-path"?:  string
}

_check: {
	tool:       string
	args?:      [...string]
	operators?: [..."incus" | "podman" | "docker"]
}

// #Check defines a validation tool invocation under x-octocompose.validate.
#Check: {
	_check
}

// #HealthCheck defines a post-start health check under x-octocompose.health.
#HealthCheck: {
	_check
	retries?:  *3 | int & >0
	interval?: *"5s" | string
}

// #Template renders a secret-bearing config file into builds/<target>/<project>/files/.
#Template: {
	content: string
	mode?:   *"0400" | =~"^0[0-7]{3}$"
}

// #XService extends a Compose service entry under services.<name>.x-octocompose.
#XService: {
	validate?:           [...#Check]
	health?:             [...#HealthCheck]
	templates?:          [string]: #Template
	"registry-rewrite"?: *true | bool
	deprecated?:         string
}

// #Chart validates a chart or standalone deployment including OctoCompose extensions.
#Chart: {
	version?: string @deprecated()
	name?:    string
	include?: [...#include]
	services?: [=~"^[a-zA-Z0-9._-]+$"]: #service & {
		"x-octocompose"?: #XService
	}
	models?: [=~"^[a-zA-Z0-9._-]+$"]:   #model
	networks?: [=~"^[a-zA-Z0-9._-]+$"]: #network
	volumes?: [=~"^[a-zA-Z0-9._-]+$"]:  #volume
	secrets?: [=~"^[a-zA-Z0-9._-]+$"]: #secret & {
		"x-octocompose"?: #XSecret
	}
	configs?: [=~"^[a-zA-Z0-9._-]+$"]: #config
	jobs?: [=~"^[a-zA-Z0-9._-]+$"]:    #job
	[=~"^x-"]: _

	meta?:            #Meta
	values?:          {...}
	// octoctl is the runtime handshake: a chart declares octoctl.extensions
	// with a *[] default and octoctl fills the list it was built with.
	octoctl?: #Octoctl
	// diagnostics is the model the chart gives back beside its compose output:
	// errors, warnings, deprecations, info, and engine refusals.
	diagnostics?: #Diagnostics
	// lifecycle declares the phases this chart's deployment runs.
	lifecycle?: #Lifecycle
	// candidates names rendered services octoctl init proposes per-service
	// feature values for (e.g. a static address); charts declare it from
	// the feature package's #Candidates.
	candidates?:      {services: [...string]}
	"x-octocompose"?: #XTopLevel
}
