package ssh

import "testing"

func TestWrapCommandsEscapesSingleQuotes(t *testing.T) {
	client := &Client{Option: &Option{sudo: true, user: "sealos"}}
	got := client.wrapCommands(`awk 'BEGIN { print "hello world" }'`)
	want := `sudo -E /bin/bash -c 'awk '\''BEGIN { print "hello world" }'\'''`
	if got != want {
		t.Fatalf("wrapCommands() = %q, want %q", got, want)
	}
}

func TestWrapCommandsKeepsRootCommandsUnchanged(t *testing.T) {
	client := &Client{Option: &Option{sudo: true, user: defaultUsername}}
	if got, want := client.wrapCommands("echo 'hello world'"), "echo 'hello world'"; got != want {
		t.Fatalf("wrapCommands() = %q, want %q", got, want)
	}
}
