package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// runtimeIsWindows records whether we are running on Windows, where
// the .netrc file is named differently.
const runtimeIsWindows = runtime.GOOS == "windows"

// gitConfig returns the value of a git configuration setting in the
// current directory's repository.
func gitConfig(name string) (string, error) {
	return git("config", "--get", name)
}

// changeIDForRef returns the Gerrit Change-Id recorded in the commit
// message of the git commit named by ref.
func changeIDForRef(ref string) (string, error) {
	msg, err := git("log", "-1", "--format=%B", ref)
	if err != nil {
		return "", fmt.Errorf("cannot find a change named %q: it is not a change number, Change-Id or URL, and %v", ref, err)
	}
	id := changeIDFromMessage(msg)
	if id == "" {
		return "", fmt.Errorf("the git commit %q has no Change-Id footer, so it has no Gerrit change", ref)
	}
	return id, nil
}

// changeIDFromMessage returns the Change-Id footer of a commit message,
// or the empty string if it has none.
func changeIDFromMessage(msg string) string {
	lines := strings.Split(strings.TrimSpace(msg), "\n")
	// The Change-Id is in the message's footer, so search upwards from
	// the end and stop at the blank line above the footer.
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			break
		}
		if id, ok := strings.CutPrefix(line, "Change-Id:"); ok {
			return strings.TrimSpace(id)
		}
	}
	return ""
}

// git runs a git command in the current directory and returns its
// standard output with surrounding white space removed.
func git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}
