package pipelinefile

import "strings"

// Template is a starter .oprelease.yml. schemaURL enables autocomplete in
// editors with the YAML language server (VS Code, JetBrains, Neovim).
func Template(name, schemaURL string) string {
	if !identRE.MatchString(name) {
		name = "my-service"
	}
	return strings.NewReplacer("{{name}}", name, "{{schema}}", schemaURL).Replace(`# yaml-language-server: $schema={{schema}}
# Ops-release.ai pipeline. Stages run in a fixed, safe order:
#   checks -> plan -> signed bundle (policy + cost gates) -> preflight
#   -> approvals -> lease-locked apply -> verify -> known-good or rollback
version: 1
name: {{name}}

trigger:
  branches: [main]          # globs, e.g. release/*
  paths: ["infra/**", "policies/**", ".oprelease.yml"]

variables:                  # TF_VAR_* in every environment
  region: us-east-1

modules:                    # predefined modules from the catalog (Modules page)
  - name: vpc
    version: 1.2.0          # vendored as infra/<workspace>/.modules/vpc

workspaces:
  - name: network
    dir: infra/network
  - name: app
    dir: infra/app
    dependsOn: [network]

checks:
  - name: Terraform format
    terraform: fmt
  - name: Terraform validate
    terraform: validate

policies:
  dir: policies
  rules:
    - id: security.baseline
      category: security
      query: data.oprelease.security.deny
    - id: network.no-public-ingress
      category: network
      query: data.oprelease.network.deny

cost:                       # monthly estimate, sealed as a signed gate
  maxIncrease: 200          # per change
  monthlyLimit: 1000

monitoring:                 # unhealthy within the window -> automatic rollback
  window: 2m
  interval: 5s
  consecutive: 3
  probes:
    - name: health endpoint
      type: http
      url: https://{{name}}.example.com/healthz
    - name: error rate under 1%
      type: prometheus
      url: http://prometheus:9090
      query: sum(rate(http_requests_total{code=~"5.."}[5m])) / sum(rate(http_requests_total[5m]))
      max: 0.01

environments:
  dev:
    variables: {instance_type: t3.small}
    cost: {monthlyLimit: 200}
  prod:
    variables: {instance_type: m5.large}
    cost: {maxIncrease: 500, monthlyLimit: 5000}
`)
}
