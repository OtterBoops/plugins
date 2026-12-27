package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

type fakeDocker struct {
	list        []container.Summary
	inspects    map[string]container.InspectResponse
	pulledIDs   map[string]string
	pullStreams map[string]string
	wakeOnPull  map[string]bool
	createErr   error
	renames     [][2]string
	created     []createdCall
	connected   [][2]string
	removed     []string
	nextCreated int
}

type createdCall struct {
	name    string
	cfg     *container.Config
	hostCfg *container.HostConfig
	netCfg  *network.NetworkingConfig
}

func (f *fakeDocker) ContainerList(context.Context, container.ListOptions) ([]container.Summary, error) {
	return f.list, nil
}

func (f *fakeDocker) ContainerInspect(_ context.Context, id string) (container.InspectResponse, error) {
	return f.inspects[id], nil
}

func (f *fakeDocker) ContainerRename(_ context.Context, id, newName string) error {
	f.renames = append(f.renames, [2]string{id, newName})
	return nil
}

func (f *fakeDocker) ContainerCreate(_ context.Context, cfg *container.Config, hc *container.HostConfig, nc *network.NetworkingConfig, _ *ocispec.Platform, name string) (container.CreateResponse, error) {
	if f.createErr != nil {
		return container.CreateResponse{}, f.createErr
	}
	f.nextCreated++
	f.created = append(f.created, createdCall{name: name, cfg: cfg, hostCfg: hc, netCfg: nc})
	return container.CreateResponse{ID: "new-" + name}, nil
}

func (f *fakeDocker) ContainerRemove(_ context.Context, id string, _ container.RemoveOptions) error {
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeDocker) NetworkConnect(_ context.Context, netID, containerID string, _ *network.EndpointSettings) error {
	f.connected = append(f.connected, [2]string{netID, containerID})
	return nil
}

func (f *fakeDocker) ImagePull(_ context.Context, ref string, _ image.PullOptions) (io.ReadCloser, error) {
	for id, wake := range f.wakeOnPull {
		if wake {
			info := f.inspects[id]
			if info.Config != nil && info.Config.Image == ref {
				info.State = &container.State{Running: true}
				f.inspects[id] = info
			}
		}
	}
	return io.NopCloser(strings.NewReader(f.pullStreams[ref])), nil
}

func (f *fakeDocker) ImageInspect(_ context.Context, ref string, _ ...client.ImageInspectOption) (image.InspectResponse, error) {
	return image.InspectResponse{ID: f.pulledIDs[ref]}, nil
}

func (f *fakeDocker) Close() error { return nil }

func TestUpdateStopped_RecreatesAndPreservesNetworkDeps(t *testing.T) {
	fd := &fakeDocker{
		list: []container.Summary{
			{ID: "run1", Names: []string{"/running-app"}, State: "running"},
			{ID: "child1", Names: []string{"/brave-browser"}, State: "created", Labels: map[string]string{labelComposeProj: "brave"}},
			{ID: "vpn1", Names: []string{"/brave-vpn"}, State: "created", Labels: map[string]string{labelComposeProj: "brave"}},
			{ID: "optout1", Names: []string{"/pinned-app"}, State: "exited", Labels: map[string]string{labelArcaneUpdater: "false"}},
		},
		inspects: map[string]container.InspectResponse{
			"vpn1": {
				ContainerJSONBase: &container.ContainerJSONBase{
					ID:         "vpn1",
					Image:      "sha256:old-vpn",
					State:      &container.State{Running: false},
					HostConfig: &container.HostConfig{},
				},
				Config: &container.Config{
					Image:  "qmcgaw/gluetun:latest",
					Labels: map[string]string{labelComposeProj: "brave", labelComposeImage: "sha256:old-vpn"},
				},
			},
			"child1": {
				ContainerJSONBase: &container.ContainerJSONBase{
					ID:         "child1",
					Image:      "sha256:same-browser",
					State:      &container.State{Running: false},
					HostConfig: &container.HostConfig{NetworkMode: "container:vpn1"},
				},
				Config: &container.Config{
					Image:    "m1k1o/neko:brave",
					Hostname: "child1-host",
					Labels:   map[string]string{labelComposeProj: "brave"},
				},
			},
		},
		pulledIDs: map[string]string{
			"qmcgaw/gluetun:latest": "sha256:new-vpn",
			"m1k1o/neko:brave":      "sha256:same-browser",
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(context.Background(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", res.Errors)
	}
	// Both vpn1 (image changed) and child1 (parent replaced) must be recreated in parent-first order.
	if len(fd.created) != 2 {
		t.Fatalf("expected 2 recreated containers, got %d (%v)", len(fd.created), res)
	}
	if fd.created[0].name != "brave-vpn" || fd.created[1].name != "brave-browser" {
		t.Fatalf("wrong order: %s then %s", fd.created[0].name, fd.created[1].name)
	}
	if got := fd.created[0].cfg.Labels[labelComposeImage]; got != "sha256:new-vpn" {
		t.Fatalf("compose image label not updated: %q", got)
	}
	if got := string(fd.created[1].hostCfg.NetworkMode); got != "container:new-brave-vpn" {
		t.Fatalf("child NetworkMode not rewritten: %q", got)
	}
	if got := fd.created[1].cfg.Hostname; got != "" {
		t.Fatalf("child Hostname must be cleared for container network mode, got %q", got)
	}
}

func TestUpdateStopped_AbortsIfContainerWakesDuringPull(t *testing.T) {
	fd := &fakeDocker{
		list: []container.Summary{
			{ID: "c1", Names: []string{"/actual-server"}, State: "exited"},
		},
		inspects: map[string]container.InspectResponse{
			"c1": {
				ContainerJSONBase: &container.ContainerJSONBase{
					ID:    "c1",
					Image: "sha256:old",
					State: &container.State{Running: false},
				},
				Config: &container.Config{Image: "actualbudget/actual-server:latest"},
			},
		},
		pulledIDs:  map[string]string{"actualbudget/actual-server:latest": "sha256:new"},
		wakeOnPull: map[string]bool{"c1": true},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(context.Background(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fd.created) != 0 || len(fd.removed) != 0 {
		t.Fatalf("should not touch container that woke during pull")
	}
	if len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "woke during pull") {
		t.Fatalf("expected woke skip, got %v", res.Skipped)
	}
}

func TestUpdateStopped_RollsBackRenameOnCreateError(t *testing.T) {
	fd := &fakeDocker{
		list: []container.Summary{
			{ID: "c1", Names: []string{"/homebox"}, State: "exited"},
		},
		inspects: map[string]container.InspectResponse{
			"c1": {
				ContainerJSONBase: &container.ContainerJSONBase{
					ID:    "c1",
					Image: "sha256:old",
					State: &container.State{Running: false},
				},
				Config: &container.Config{Image: "ghcr.io/sysadminsmedia/homebox:latest"},
			},
		},
		pulledIDs: map[string]string{"ghcr.io/sysadminsmedia/homebox:latest": "sha256:new"},
		createErr: errors.New("boom"),
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(context.Background(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Errors) != 1 {
		t.Fatalf("expected 1 error, got %v", res.Errors)
	}
	if len(fd.renames) != 2 || fd.renames[0][1] != "homebox"+backupSuffix || fd.renames[1][1] != "homebox" {
		t.Fatalf("expected rollback rename, got %v", fd.renames)
	}
	if len(fd.removed) != 0 {
		t.Fatalf("must not remove old container when create fails")
	}
}

func TestUpdateStopped_PreservesAnonymousVolumesAndSkipsPinnedDigests(t *testing.T) {
	fd := &fakeDocker{
		list: []container.Summary{
			{ID: "c1", Names: []string{"/anon-app"}, State: "exited"},
			{ID: "c2", Names: []string{"/pinned-digest"}, State: "exited"},
		},
		inspects: map[string]container.InspectResponse{
			"c1": {
				ContainerJSONBase: &container.ContainerJSONBase{
					ID:         "c1",
					Image:      "sha256:old",
					State:      &container.State{Running: false},
					HostConfig: &container.HostConfig{Binds: []string{"named-vol:/data"}},
				},
				Mounts: []container.MountPoint{
					{Type: mount.TypeVolume, Name: "named-vol", Destination: "/data", RW: true},
					{Type: mount.TypeVolume, Name: "deadbeef1234", Destination: "/var/lib/app", RW: true},
				},
				Config: &container.Config{Image: "example/app:latest"},
			},
			"c2": {
				ContainerJSONBase: &container.ContainerJSONBase{
					ID:    "c2",
					Image: "sha256:abc",
					State: &container.State{Running: false},
				},
				Config: &container.Config{Image: "example/app@sha256:11112222"},
			},
		},
		pulledIDs: map[string]string{
			"example/app:latest": "sha256:new",
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(context.Background(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fd.created) != 1 || fd.created[0].name != "anon-app" {
		t.Fatalf("expected only anon-app recreated, got %+v (res=%+v)", fd.created, res)
	}
	binds := fd.created[0].hostCfg.Binds
	if len(binds) != 2 || binds[0] != "named-vol:/data" || binds[1] != "deadbeef1234:/var/lib/app" {
		t.Fatalf("anonymous volume not preserved in Binds: %v", binds)
	}
}

func TestUpdateStopped_PullStreamErrorMultiNetAndStaleIDCleanup(t *testing.T) {
	oldID := "abcdef1234567890abcdef1234567890"
	shortID := oldID[:12]
	fd := &fakeDocker{
		list: []container.Summary{
			{ID: oldID, Names: []string{"/multi-net"}, State: "exited"},
			{ID: "badpull", Names: []string{"/rate-limited"}, State: "exited"},
		},
		inspects: map[string]container.InspectResponse{
			oldID: {
				ContainerJSONBase: &container.ContainerJSONBase{
					ID:         oldID,
					Image:      "sha256:old",
					State:      &container.State{Running: false},
					HostConfig: &container.HostConfig{},
				},
				Config: &container.Config{
					Image:    "example/multi:latest",
					Hostname: shortID,
				},
				NetworkSettings: &container.NetworkSettings{
					Networks: map[string]*network.EndpointSettings{
						"alpha": {Aliases: []string{"multi-net", shortID}},
						"beta":  {Aliases: []string{"multi-net", shortID}},
					},
				},
			},
			"badpull": {
				ContainerJSONBase: &container.ContainerJSONBase{
					ID:    "badpull",
					Image: "sha256:old",
					State: &container.State{Running: false},
				},
				Config: &container.Config{Image: "example/limited:latest"},
			},
		},
		pulledIDs: map[string]string{
			"example/multi:latest":   "sha256:new",
			"example/limited:latest": "sha256:old",
		},
		pullStreams: map[string]string{
			"example/multi:latest":   "{\"status\":\"Pull complete\"}\n",
			"example/limited:latest": "{\"error\":\"toomanyrequests\"}\n",
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(context.Background(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Updated) != 1 || res.Updated[0] != "multi-net" {
		t.Fatalf("expected multi-net updated, got %v", res.Updated)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "toomanyrequests") {
		t.Fatalf("expected pull stream error, got %v", res.Errors)
	}
	if got := fd.created[0].cfg.Hostname; got != "" {
		t.Fatalf("stale shortID hostname not cleared: %q", got)
	}
	if len(fd.created[0].netCfg.EndpointsConfig) != 1 {
		t.Fatalf("expected 1 primary network in ContainerCreate, got %d", len(fd.created[0].netCfg.EndpointsConfig))
	}
	if got := fd.created[0].netCfg.EndpointsConfig["alpha"].Aliases; len(got) != 1 || got[0] != "multi-net" {
		t.Fatalf("stale shortID alias not stripped: %v", got)
	}
	if len(fd.connected) != 1 || fd.connected[0][0] != "beta" || fd.connected[0][1] != "new-multi-net" {
		t.Fatalf("extra network not connected: %v", fd.connected)
	}
}
