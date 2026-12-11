// Package leakcheck scans tracked and nonignored untracked files before staging.
// It derives tokens at runtime from kubeconfig context, cluster, user, and namespace names,
// including AWS account IDs and ARN tails in those names. No private names belong in source.
// See .leakcheck.example for extra denylist inputs and AGENTS.md for contributor policy.
package leakcheck
