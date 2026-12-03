package agents

import "testing"

func TestDefinitionDerivesDirectoryNamesFromKind(t *testing.T) {
	definition := Definition{Kind: "sample"}
	if flag := definition.DirFlag(); flag != "sample-dir" {
		t.Errorf("DirFlag() = %q, want sample-dir", flag)
	}
	if env := definition.DirsEnv(); env != "AGTLOG_SAMPLE_DIRS" {
		t.Errorf("DirsEnv() = %q, want AGTLOG_SAMPLE_DIRS", env)
	}
}
