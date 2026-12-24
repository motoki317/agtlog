// Package leakcheck guards committable files against local names. It reads the names from the
// kubeconfig at runtime, because no private name belongs in source. .leakcheck.example tells
// how to add others.
package leakcheck
