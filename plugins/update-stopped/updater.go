package main

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const (
	labelArcaneUpdater = "com.getarcaneapp.arcane.updater"
	labelComposeProj   = "com.docker.compose.project"
	labelComposeImage  = "com.docker.compose.image"
	backupSuffix       = "-update-stopped-old"
)

// dockerAPI is the minimal Docker Engine surface used by Updater (keeps tests simple).
type dockerAPI interface {
	ContainerList(ctx context.Context, options client.ContainerListOptions) (client.ContainerListResult, error)
	ContainerInspect(ctx context.Context, containerID string, options client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ContainerRename(ctx context.Context, containerID string, options client.ContainerRenameOptions) (client.ContainerRenameResult, error)
	ContainerCreate(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	ContainerRemove(ctx context.Context, containerID string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	NetworkConnect(ctx context.Context, networkID string, options client.NetworkConnectOptions) (client.NetworkConnectResult, error)
	ImagePull(ctx context.Context, refStr string, options client.ImagePullOptions) (client.ImagePullResponse, error)
	ImageInspect(ctx context.Context, imageID string, inspectOpts ...client.ImageInspectOption) (client.ImageInspectResult, error)
	Close() error
}

type Options struct {
	Exclude    map[string]bool
	DryRun     bool
	OnProgress func(percent int, message string)
}

type Result struct {
	Updated []string
	Skipped []string
	Errors  []string
}

func (r Result) Summary() string {
	return fmt.Sprintf("%d updated, %d skipped, %d errors", len(r.Updated), len(r.Skipped), len(r.Errors))
}

type Updater struct {
	cli dockerAPI
}

func NewDockerUpdater() (*Updater, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("connect docker socket: %w", err)
	}
	return &Updater{cli: cli}, nil
}

func (u *Updater) Close() error {
	return u.cli.Close()
}

type candidate struct {
	id      string
	name    string
	inspect container.InspectResponse
	netDep  string // parent container ID or name if NetworkMode is "container:<ref>"
}

type StoppedContainer struct {
	Name        string `json:"name"`
	Project     string `json:"project"`
	Image       string `json:"image"`
	ImageID     string `json:"imageId,omitempty"`
	State       string `json:"state"`
	Excluded    bool   `json:"excluded"`
	LabelOptOut bool   `json:"labelOptOut"`
}

// ListStopped returns all stopped (created/exited) containers for the status UI without pulling images.
func (u *Updater) ListStopped(ctx context.Context, exclude map[string]bool) ([]StoppedContainer, error) {
	list, err := u.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	var out []StoppedContainer
	for _, c := range list.Items {
		name := cleanName(c.Names)
		if (c.State != container.StateExited && c.State != container.StateCreated) || strings.HasSuffix(name, backupSuffix) {
			continue
		}
		imgRef := c.Image
		if isRawImageID(imgRef) {
			if info, err := u.cli.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{}); err == nil && info.Container.Config != nil && info.Container.Config.Image != "" {
				imgRef = info.Container.Config.Image
			}
		}
		proj := c.Labels[labelComposeProj]
		labelOff := strings.EqualFold(c.Labels[labelArcaneUpdater], "false")
		excluded := exclude[name] || (proj != "" && exclude[proj])
		out = append(out, StoppedContainer{
			Name:        name,
			Project:     proj,
			Image:       imgRef,
			ImageID:     c.ImageID,
			State:       string(c.State),
			Excluded:    excluded,
			LabelOptOut: labelOff,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// UpdateStopped pulls newer images for stopped (created/exited) containers and recreates them without starting.
func (u *Updater) UpdateStopped(ctx context.Context, opts Options) (Result, error) {
	var res Result

	list, err := u.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return res, fmt.Errorf("list containers: %w", err)
	}

	var items []candidate
	for _, c := range list.Items {
		name := cleanName(c.Names)
		if c.State != container.StateExited && c.State != container.StateCreated {
			continue
		}
		if shouldSkip(name, c.Labels, opts.Exclude) {
			res.Skipped = append(res.Skipped, name)
			continue
		}
		insp, err := u.cli.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: inspect: %v", name, err))
			continue
		}
		info := insp.Container
		if info.Config == nil || info.Config.Image == "" {
			res.Skipped = append(res.Skipped, name)
			continue
		}
		items = append(items, candidate{
			id:      c.ID,
			name:    name,
			inspect: info,
			netDep:  networkParentID(info.HostConfig),
		})
	}

	ordered := orderByNetworkDep(items)
	// Map old container ID/name -> new container ID so network_mode: container:<ref> children follow recreated parents.
	replaced := make(map[string]string)

	for i, item := range ordered {
		if opts.OnProgress != nil && len(ordered) > 0 {
			pct := (i * 95) / len(ordered)
			opts.OnProgress(pct, fmt.Sprintf("Checking %s (%d/%d)", item.name, i+1, len(ordered)))
		}
		newParentID, parentReplaced := replaced[item.netDep]
		ref := item.inspect.Config.Image

		pulledID, err := u.pullImage(ctx, ref)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: pull %s: %v", item.name, ref, err))
			continue
		}

		imageChanged := pulledID != "" && pulledID != item.inspect.Image
		if !imageChanged && !parentReplaced {
			res.Skipped = append(res.Skipped, item.name)
			continue
		}

		// Re-check live state after the slow pull so we never clobber a container Sablier just woke up.
		freshRes, err := u.cli.ContainerInspect(ctx, item.id, client.ContainerInspectOptions{})
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: re-inspect: %v", item.name, err))
			continue
		}
		fresh := freshRes.Container
		if fresh.State != nil && fresh.State.Running {
			res.Skipped = append(res.Skipped, item.name+" (woke during pull)")
			continue
		}

		if opts.DryRun {
			res.Updated = append(res.Updated, item.name+" (dry-run)")
			continue
		}

		newID, err := u.recreateStopped(ctx, item.name, fresh, pulledID, newParentID)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", item.name, err))
			continue
		}
		replaced[item.id] = newID
		replaced[item.name] = newID
		res.Updated = append(res.Updated, item.name)
	}

	return res, nil
}

func (u *Updater) pullImage(ctx context.Context, ref string) (string, error) {
	// Skip local-only, digest-pinned, or raw image IDs that should not be pulled by tag.
	if strings.HasSuffix(ref, ":local") || strings.Contains(ref, "@sha256:") || isRawImageID(ref) {
		return "", nil
	}
	rc, err := u.cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return "", err
	}
	waitErr := rc.Wait(ctx)
	closeErr := rc.Close()
	if waitErr != nil {
		return "", waitErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	info, err := u.cli.ImageInspect(ctx, ref)
	if err != nil {
		return "", err
	}
	return info.ID, nil
}

func (u *Updater) recreateStopped(ctx context.Context, name string, old container.InspectResponse, newImageID, newNetParentID string) (string, error) {
	shortID := old.ID
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}

	cfg := *old.Config
	if cfg.Hostname == shortID {
		cfg.Hostname = ""
	}
	if old.Config.Labels != nil {
		cfg.Labels = maps.Clone(old.Config.Labels)
		if newImageID != "" {
			if _, hasComposeImg := cfg.Labels[labelComposeImage]; hasComposeImg {
				cfg.Labels[labelComposeImage] = newImageID
			}
		}
	}

	var hostCfg *container.HostConfig
	if old.HostConfig != nil {
		hc := *old.HostConfig
		hc.Binds = preserveAnonymousVolumes(hc.Binds, hc.Mounts, old.Mounts)
		if newNetParentID != "" {
			hc.NetworkMode = container.NetworkMode("container:" + newNetParentID)
		}
		hostCfg = &hc
	}

	endpoints := buildEndpointSettings(old.NetworkSettings, shortID)
	if hostCfg != nil {
		if hostCfg.NetworkMode.IsContainer() || hostCfg.NetworkMode.IsHost() {
			cfg.Hostname = ""
			cfg.Domainname = ""
			endpoints = nil
		} else if hostCfg.NetworkMode.IsNone() {
			endpoints = nil
		}
	}

	// Pass at most one network to ContainerCreate (Docker API < 1.44 rejects >1),
	// then connect any extra networks after creation.
	var createNetCfg *network.NetworkingConfig
	var extraNets []string
	if len(endpoints) > 0 {
		netNames := slices.Sorted(maps.Keys(endpoints))
		primary := netNames[0]
		createNetCfg = &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{
				primary: endpoints[primary],
			},
		}
		extraNets = netNames[1:]
	}

	backupName := name + backupSuffix
	if _, err := u.cli.ContainerRename(ctx, old.ID, client.ContainerRenameOptions{NewName: backupName}); err != nil {
		return "", fmt.Errorf("rename old container: %w", err)
	}

	created, err := u.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:           &cfg,
		HostConfig:       hostCfg,
		NetworkingConfig: createNetCfg,
		Name:             name,
	})
	if err != nil {
		// Roll back the rename so the original stopped container stays intact.
		_, _ = u.cli.ContainerRename(ctx, old.ID, client.ContainerRenameOptions{NewName: name})
		return "", fmt.Errorf("create container: %w", err)
	}

	for _, netName := range extraNets {
		if _, err := u.cli.NetworkConnect(ctx, netName, client.NetworkConnectOptions{
			Container:      created.ID,
			EndpointConfig: endpoints[netName],
		}); err != nil {
			_, _ = u.cli.ContainerRemove(ctx, created.ID, client.ContainerRemoveOptions{Force: true})
			_, _ = u.cli.ContainerRename(ctx, old.ID, client.ContainerRenameOptions{NewName: name})
			return "", fmt.Errorf("connect network %s: %w", netName, err)
		}
	}

	if _, err := u.cli.ContainerRemove(ctx, old.ID, client.ContainerRemoveOptions{}); err != nil {
		return created.ID, fmt.Errorf("created %s but failed to remove backup %s: %w", created.ID, backupName, err)
	}
	return created.ID, nil
}

func preserveAnonymousVolumes(binds []string, hcMounts []mount.Mount, active []container.MountPoint) []string {
	out := slices.Clone(binds)
	seen := make(map[string]bool, len(out)+len(hcMounts))
	for _, b := range out {
		parts := strings.Split(b, ":")
		if len(parts) >= 2 {
			seen[parts[1]] = true
		}
	}
	for _, m := range hcMounts {
		if m.Target != "" {
			seen[m.Target] = true
		}
	}
	for _, m := range active {
		if m.Type != mount.TypeVolume || m.Name == "" || m.Destination == "" || seen[m.Destination] {
			continue
		}
		spec := m.Name + ":" + m.Destination
		if !m.RW {
			spec += ":ro"
		}
		out = append(out, spec)
		seen[m.Destination] = true
	}
	return out
}

func buildEndpointSettings(ns *container.NetworkSettings, shortID string) map[string]*network.EndpointSettings {
	if ns == nil || len(ns.Networks) == 0 {
		return nil
	}
	endpoints := make(map[string]*network.EndpointSettings, len(ns.Networks))
	for netName, ep := range ns.Networks {
		if ep == nil {
			continue
		}
		clone := ep.Copy()
		// Clear runtime-assigned fields so Docker assigns cleanly on next start.
		clone.EndpointID = ""
		clone.Gateway = netip.Addr{}
		clone.IPAddress = netip.Addr{}
		clone.IPPrefixLen = 0
		clone.IPv6Gateway = netip.Addr{}
		clone.GlobalIPv6Address = netip.Addr{}
		clone.GlobalIPv6PrefixLen = 0
		clone.MacAddress = nil
		if len(clone.Aliases) > 0 {
			aliases := make([]string, 0, len(clone.Aliases))
			for _, a := range clone.Aliases {
				if a != shortID {
					aliases = append(aliases, a)
				}
			}
			clone.Aliases = aliases
		}
		endpoints[netName] = clone
	}
	return endpoints
}

func shouldSkip(name string, labels map[string]string, exclude map[string]bool) bool {
	if strings.HasSuffix(name, backupSuffix) {
		return true
	}
	if strings.EqualFold(labels[labelArcaneUpdater], "false") {
		return true
	}
	if exclude[name] {
		return true
	}
	if proj := labels[labelComposeProj]; proj != "" && exclude[proj] {
		return true
	}
	return false
}

func networkParentID(hc *container.HostConfig) string {
	if hc == nil {
		return ""
	}
	mode := string(hc.NetworkMode)
	if id, ok := strings.CutPrefix(mode, "container:"); ok {
		return id
	}
	return ""
}

// orderByNetworkDep puts network_mode parents before their children so children get the new parent ID.
func orderByNetworkDep(items []candidate) []candidate {
	byRef := make(map[string]candidate, len(items)*2)
	for _, it := range items {
		byRef[it.id] = it
		if it.name != "" {
			byRef[it.name] = it
		}
	}
	// Deterministic base order by name.
	sorted := make([]candidate, len(items))
	copy(sorted, items)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })

	visited := make(map[string]bool, len(items))
	out := make([]candidate, 0, len(items))
	var visit func(c candidate)
	visit = func(c candidate) {
		if visited[c.id] {
			return
		}
		visited[c.id] = true
		if c.netDep != "" {
			if parent, ok := byRef[c.netDep]; ok {
				visit(parent)
			}
		}
		out = append(out, c)
	}
	for _, it := range sorted {
		visit(it)
	}
	return out
}

func cleanName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return strings.TrimPrefix(names[0], "/")
}

func isRawImageID(ref string) bool {
	if strings.HasPrefix(ref, "sha256:") {
		return true
	}
	// 12+ hex chars with no ":" or "/" (like "7743465f7013").
	if len(ref) >= 12 && !strings.ContainsAny(ref, ":/") {
		for _, r := range ref {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
				return false
			}
		}
		return true
	}
	return false
}
