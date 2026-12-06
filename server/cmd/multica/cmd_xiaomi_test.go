package main

import (
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestXiaomiLocks(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "Projects", "xiaoai-codex-voice", ".runtime")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "listener.lock")
	external, ok, err := tryLockDaemonProfile(path)
	if err != nil || !ok {
		t.Fatal("fixture lock", err)
	}
	defer external.Close()
	if release, err := lockXiaomi(home, false, path); err == nil {
		release()
		t.Fatal("started over active listener")
	}
	release, err := lockXiaomi(home, true, "")
	if err != nil {
		t.Fatal("discovery blocked by listener", err)
	}
	if next, err := lockXiaomi(home, true, ""); err == nil {
		next()
		t.Fatal("duplicate bridge")
	}
	release()
	external.Close()
	release, err = lockXiaomi(home, false, path)
	if err != nil {
		t.Fatal("duplicate path should be locked once", err)
	}
	release()
}

func TestXiaomiCheckRejectsMissingProduct(t *testing.T) {
	cmd := newXiaomiCommand()
	cmd.SetArgs([]string{"check", "--check-training", "Example"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--training-product-id") {
		t.Fatal(err)
	}
}

func TestXiaomiProfileKeepsCredentialAndServerTogether(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(cli.TaskConfigRootEnv, "")
	if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{ServerURL: "https://member.example.test", WorkspaceID: uuid.NewString(), Token: "member"}, "voice"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_SERVER_URL", "https://unrelated.example.test")
	t.Setenv("MULTICA_TOKEN", "other")
	cmd := &cobra.Command{Use: "listen"}
	cmd.Flags().String("profile", "voice", "")
	cmd.Flags().String("server-url", "", "")
	cmd.Flags().String("workspace-id", "", "")
	client, err := xiaomiClient(cmd)
	if err != nil || client.BaseURL != "https://member.example.test" || client.Token != "member" {
		t.Fatal("profile used an unrelated credential or origin")
	}
	cmd.Flags().Set("server-url", "https://other.example.test")
	if _, err := xiaomiClient(cmd); err == nil {
		t.Fatal("redirected profile accepted")
	}
}
