// cps-install installs the native plugin into an existing CPA/VibeProxy config.
// It never replaces the host binary, edits OAuth files, or starts the service.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"gopkg.in/yaml.v3"
)

const pluginID = "claude-weekly-share"

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		fatal(err)
	}
	config := flag.String("config", filepath.Join(home, ".cli-proxy-api", "config.yaml"), "persistent CPA/VibeProxy override YAML (never merged-config.yaml)")
	library := flag.String("library", "", "native plugin library to install")
	enable := flag.Bool("enable", false, "enable conservative official-percentage delta metering")
	dry := flag.Bool("dry-run", false, "validate and print paths without changing files")
	flag.Parse()
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	if *library == "" {
		*library = filepath.Join("dist", pluginID+ext)
	}
	path, err := filepath.Abs(*config)
	if err != nil {
		fatal(err)
	}
	if filepath.Base(path) == "merged-config.yaml" {
		fatal(errors.New("use the persistent config.yaml; VibeProxy regenerates merged-config.yaml"))
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		fatal(errors.New("only macOS ARM64 and Linux are supported"))
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH != "arm64" {
		fatal(errors.New("Intel macOS is not supported"))
	}
	if filepath.Ext(*library) != ext {
		fatal(errors.New("library extension does not match this operating system"))
	}
	pluginDir := filepath.Join(filepath.Dir(path), "plugins")
	dataDir := filepath.Join(filepath.Dir(path), "cps-data")
	destination := filepath.Join(pluginDir, runtime.GOOS, runtime.GOARCH, pluginID+ext)
	original, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fatal(err)
	}
	updated, enabled, err := mergeConfig(original, pluginDir, dataDir, *enable)
	if err != nil {
		fatal(err)
	}
	binary, err := os.ReadFile(*library)
	if err != nil {
		fatal(err)
	}
	if len(binary) < 1024 {
		fatal(errors.New("plugin library is too small"))
	}
	fmt.Println("Config:", path)
	fmt.Println("Library:", destination)
	fmt.Println("Budget enforcement enabled:", enabled)
	if *dry {
		fmt.Println("Dry run: no files changed.")
		return
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		fatal(err)
	}
	backupDir := filepath.Join(filepath.Dir(path), "cps-backups", time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err = os.MkdirAll(backupDir, 0700); err != nil {
		fatal(err)
	}
	if len(original) != 0 {
		if err = os.WriteFile(filepath.Join(backupDir, "config.yaml"), original, 0600); err != nil {
			fatal(err)
		}
	}
	previous, readErr := os.ReadFile(destination)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		fatal(readErr)
	}
	if readErr == nil {
		if err = os.WriteFile(filepath.Join(backupDir, pluginID+ext), previous, 0700); err != nil {
			fatal(err)
		}
	}
	if err = atomicWrite(destination, binary, 0755); err != nil {
		fatal(err)
	}
	if err = atomicWrite(path, updated, 0600); err != nil {
		if readErr == nil {
			_ = atomicWrite(destination, previous, 0755)
		} else {
			_ = os.Remove(destination)
		}
		fatal(err)
	}
	fmt.Println("Backup:", backupDir)
	fmt.Println("Installed. Restart CPA/VibeProxy, or let VibeProxy reload its persistent override.")
	if !enabled {
		fmt.Println("Plugin is installed but disabled. Use --enable to activate conservative official-percentage delta metering.")
	}
}

func fatal(err error) { fmt.Fprintln(os.Stderr, "cps-install:", err); os.Exit(1) }

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }
func value(n *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}
func set(n *yaml.Node, key string, v *yaml.Node) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content[i+1] = v
			return
		}
	}
	n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v)
}
func scalar(v any) *yaml.Node { n := &yaml.Node{}; _ = n.Encode(v); return n }
func section(n *yaml.Node, key string) (*yaml.Node, error) {
	v := value(n, key)
	if v == nil {
		v = mapping()
		set(n, key, v)
	}
	if v.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	return v, nil
}

func mergeConfig(raw []byte, pluginDir, dataDir string, enable bool) ([]byte, bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, false, errors.New("cannot parse existing config YAML; no files changed")
	}
	if len(doc.Content) == 0 {
		doc.Content = []*yaml.Node{mapping()}
		doc.Kind = yaml.DocumentNode
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, false, errors.New("config root must be a mapping")
	}
	// Decode once as well: yaml.v3 detects duplicate keys instead of silently
	// rewriting an ambiguous config or dropping an unrelated provider setting.
	var check map[string]any
	if err := doc.Decode(&check); err != nil {
		return nil, false, errors.New("existing config contains duplicate or invalid keys")
	}
	plugins, err := section(root, "plugins")
	if err != nil {
		return nil, false, err
	}
	if value(plugins, "enabled") == nil || enable {
		set(plugins, "enabled", scalar(true))
	}
	if v := value(plugins, "dir"); v != nil && v.Value != pluginDir {
		return nil, false, errors.New("existing plugins.dir differs from the default install directory; preserve it and install the library manually")
	}
	set(plugins, "dir", scalar(pluginDir))
	configs, err := section(plugins, "configs")
	if err != nil {
		return nil, false, err
	}
	cfg, err := section(configs, pluginID)
	if err != nil {
		return nil, false, err
	}
	defaults := map[string]any{"enabled": false, "priority": 100, "data_dir": dataDir, "poll_interval": "5m", "max_quota_age": "15m"}
	// Use a fixed order for readable, repeatable YAML.
	for _, key := range []string{"enabled", "priority", "data_dir", "poll_interval", "max_quota_age"} {
		if value(cfg, key) == nil {
			set(cfg, key, scalar(defaults[key]))
		}
	}
	set(cfg, "metering_mode", scalar("official_percentage_delta"))
	if enable {
		set(cfg, "enabled", scalar(true))
	}
	var enabled bool
	if err = value(cfg, "enabled").Decode(&enabled); err != nil {
		return nil, false, errors.New("plugin enabled must be a boolean")
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err = encoder.Encode(&doc); err != nil {
		return nil, false, err
	}
	return output.Bytes(), enabled, encoder.Close()
}

func atomicWrite(path string, raw []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".cps-install-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
