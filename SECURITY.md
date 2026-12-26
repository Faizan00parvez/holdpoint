# Security Policy

## Supported versions

Holdpoint is currently in `v0.1.x`. Security fixes land on the latest `v0.1.x` release line.

| Version | Supported |
| --- | --- |
| `v0.1.x` | Yes |
| `< v0.1.0` | No |

## Threat model note

Holdpoint runs offline against local YAML files and in-memory Prometheus fixture responses. It does not connect to Kubernetes clusters, read kubeconfigs, load cluster credentials, or send real Prometheus traffic. The optional `conformance/` test suite is the only code that talks to a cluster, and it is gated behind the `conformance` build tag for local development and CI.

## Reporting a vulnerability

Please do not open a public GitHub issue for security vulnerabilities.

Report issues privately through GitHub Security Advisories:
https://github.com/Faizan00parvez/holdpoint/security/advisories/new

Include the Holdpoint version, steps or minimal YAML files to reproduce the issue, and the impact you observed. Strip any tokens, credentials, private URLs, or internal hostnames before submitting.
