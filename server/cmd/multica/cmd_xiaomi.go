package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/xiaomi"
	"github.com/spf13/cobra"
)

func newXiaomiCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "xiaomi", Short: "Connect local Xiaomi OH2P speakers to agent Chat", GroupID: groupRuntime}
	var token, product, alias, sharedLock string
	cmd.PersistentFlags().StringVar(&token, "mi-token", "", "Xiaomi session file (default ~/.multica/xiaomi-session.json)")
	for _, spec := range []struct{ name, description string }{
		{"login", "Authorize this computer with a Xiaomi account QR code"},
		{"check", "Count compatible speakers and optionally inspect private training"},
		{"discover", "Publish the speaker picker without listening"},
		{"listen", "Route trained voice questions to native agent Chat"},
	} {
		sub := &cobra.Command{Use: spec.name, Short: spec.description, Args: cobra.NoArgs}
		sub.RunE = func(cmd *cobra.Command, _ []string) error {
			if err := requireHumanLocalCommand("multica xiaomi"); err != nil {
				return err
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			path := expandXiaomiPath(home, token)
			if path == "" {
				path = filepath.Join(home, ".multica", "xiaomi-session.json")
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			switch cmd.Name() {
			case "login":
				err = xiaomi.Login(ctx, path, func(image string) error {
					fmt.Fprintf(cmd.OutOrStdout(), "Open this image and scan it with your Xiaomi account app to approve login:\n%s\n", image)
					return nil
				})
				if ctx.Err() != nil {
					return nil
				}
				if err == nil {
					fmt.Fprintln(cmd.OutOrStdout(), "Xiaomi authorization saved.")
				}
				return err
			case "check":
				if alias != "" && product == "" {
					return errors.New("--check-training requires --training-product-id")
				}
				cloud, err := xiaomi.Open(path)
				if err != nil {
					return err
				}
				return cloud.Check(ctx, cmd.OutOrStdout(), alias, product)
			default:
				client, err := xiaomiClient(cmd)
				if err != nil {
					return err
				}
				if err = xiaomi.ValidateClient(client); err != nil {
					return err
				}
				discover := cmd.Name() == "discover"
				release, err := lockXiaomi(home, discover, expandXiaomiPath(home, sharedLock))
				if err != nil {
					return err
				}
				defer release()
				return xiaomi.Run(ctx, client, path, product, discover, cmd.OutOrStdout())
			}
		}
		if spec.name == "check" || spec.name == "listen" {
			sub.Flags().StringVar(&product, "training-product-id", "", "OH2P product app ID (listen authorizes creation of missing private rules)")
		}
		if spec.name == "check" {
			sub.Flags().StringVar(&alias, "check-training", "", "Read back the private training for this call name")
		}
		if spec.name == "listen" {
			sub.Flags().StringVar(&sharedLock, "shared-lock", "", "Additional lock file used by an existing speaker service")
		}
		cmd.AddCommand(sub)
	}
	return cmd
}

func xiaomiClient(cmd *cobra.Command) (*cli.APIClient, error) {
	profile := resolveProfile(cmd)
	if profile != "" && (profile == "." || profile == ".." || strings.ContainsAny(profile, `/\`)) {
		return nil, errors.New("invalid Multica profile name")
	}
	explicit := cmd.Flags().Changed("server-url") || cmd.Flags().Changed("workspace-id")
	if profile != "" && explicit {
		return nil, errors.New("use the profile's own server and workspace with --profile")
	}
	if profile == "" && (explicit || os.Getenv("MULTICA_TOKEN") != "") {
		server := tryResolveExplicitServerURL(cmd)
		workspace := cli.FlagOrEnv(cmd, "workspace-id", "MULTICA_WORKSPACE_ID", "")
		token := os.Getenv("MULTICA_TOKEN")
		if server == "" || workspace == "" || token == "" {
			return nil, errors.New("set MULTICA_TOKEN with --server-url and --workspace-id")
		}
		return cli.NewAPIClient(server, workspace, token), nil
	}
	// Keep the stored member token paired with the server that issued it.
	cfg, err := cli.LoadCLIConfigForProfile(profile)
	if err != nil {
		return nil, err
	}
	return cli.NewAPIClient(normalizeAPIBaseURL(cfg.ServerURL), cfg.WorkspaceID, cfg.Token), nil
}

func expandXiaomiPath(home, path string) string {
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	return path
}

func lockXiaomi(home string, discover bool, shared string) (func(), error) {
	dir := filepath.Join(home, ".multica")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	paths := []string{filepath.Join(dir, "xiaomi-voice.lock")}
	if !discover {
		legacy := filepath.Join(home, "Projects", "xiaoai-codex-voice", ".runtime")
		if info, err := os.Stat(legacy); err == nil && info.IsDir() {
			paths = append(paths, filepath.Join(legacy, "listener.lock"))
		} else if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if shared != "" {
			paths = append(paths, shared)
		}
	}
	var files []*os.File
	release := func() {
		for _, f := range files {
			f.Close()
		}
	}
	seen := map[string]bool{}
	for _, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			release()
			return nil, err
		}
		if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
			absolute = resolved
		}
		if seen[absolute] {
			continue
		}
		f, acquired, err := tryLockDaemonProfile(absolute)
		if err != nil {
			release()
			return nil, err
		}
		if !acquired {
			release()
			return nil, errors.New("another local speaker listener is running")
		}
		files = append(files, f)
		seen[absolute] = true
	}
	return release, nil
}
