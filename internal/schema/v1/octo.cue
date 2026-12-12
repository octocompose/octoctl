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

// #XTopLevel defines the top-level x-octocompose block in compose.yaml / docker-compose.yaml / compose.cue.
#XTopLevel: {
	charts?: [#ChartInstance, ...#ChartInstance]
	octoctl?: #Octoctl
}

// #Octoctl holds octoctl runtime configuration (global ~/.config/octocompose/config.yaml and per-deployment x-octocompose.octoctl).
#Octoctl: {
	operator?: "incus" | "nerdctl" | "podman" | "docker"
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
		nerdctl?: [string]: #FeatureContext
		podman?:  [string]: #FeatureContext
		docker?:  [string]: #FeatureContext
	}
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
	operators?: [..."incus" | "nerdctl" | "podman" | "docker"]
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
	// candidates names rendered services octoctl init proposes per-service
	// feature values for (e.g. a static address); charts declare it from
	// the feature package's #Candidates.
	candidates?:      {services: [...string]}
	"x-octocompose"?: #XTopLevel
}
