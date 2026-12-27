package main

import (
	"context"
	"errors"
	"io"
	"iter"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

type fakePullResponse struct {
	io.ReadCloser
	waitErr error
}

func (f fakePullResponse) JSONMessages(context.Context) iter.Seq2[jsonstream.Message, error] {
	return func(func(jsonstream.Message, error) bool) {}
}

func (f fakePullResponse) Wait(context.Context) error { return f.waitErr }

type fakeDocker struct {
	list       []container.Summary
	inspects   map[string]container.InspectResponse
	pulledIDs  map[string]string
	pullErrs   map[string]error
	wakeOnPull map[string]bool
	createErr  error
	renames    [][2]string
	created    []client.ContainerCreateOptions
	connected  [][2]string
	removed    []string
}

func (f *fakeDocker) ContainerList(context.Context, client.ContainerListOptions) (client.ContainerListResult, error) {
	return client.ContainerListResult{Items: f.list}, nil
}

func (f *fakeDocker) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	return client.ContainerInspectResult{Container: f.inspects[id]}, nil
}

func (f *fakeDocker) ContainerRename(_ context.Context, id string, opts client.ContainerRenameOptions) (client.ContainerRenameResult, error) {
	f.renames = append(f.renames, [2]string{id, opts.NewName})
	return client.ContainerRenameResult{}, nil
}

func (f *fakeDocker) ContainerCreate(_ context.Context, opts client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	if f.createErr != nil {
		return client.ContainerCreateResult{}, f.createErr
	}
	f.created = append(f.created, opts)
	return client.ContainerCreateResult{ID: "new-" + opts.Name}, nil
}

func (f *fakeDocker) ContainerRemove(_ context.Context, id string, _ client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	f.removed = append(f.removed, id)
	return client.ContainerRemoveResult{}, nil
}

func (f *fakeDocker) NetworkConnect(_ context.Context, netID string, opts client.NetworkConnectOptions) (client.NetworkConnectResult, error) {
	f.connected = append(f.connected, [2]string{netID, opts.Container})
	return client.NetworkConnectResult{}, nil
}

func (f *fakeDocker) ImagePull(_ context.Context, ref string, _ client.ImagePullOptions) (client.ImagePullResponse, error) {
	for id, wake := range f.wakeOnPull {
		if wake {
			info := f.inspects[id]
			if info.Config != nil && info.Config.Image == ref {
				info.State = &container.State{Running: true}
				f.inspects[id] = info
			}
		}
	}
	return fakePullResponse{
		ReadCloser: io.NopCloser(strings.NewReader("")),
		waitErr:    f.pullErrs[ref],
	}, nil
}

func (f *fakeDocker) ImageInspect(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	return client.ImageInspectResult{InspectResponse: image.InspectResponse{ID: f.pulledIDs[ref]}}, nil
}

func (f *fakeDocker) Close() error { return nil }

func TestUpdateStopped_RecreatesAndPreservesNetworkDeps(t *testing.T) {
	fd := &fakeDocker{
		list: []container.Summary{
			{ID: "run1", Names: []string{"/running-app"}, State: container.StateRunning},
			{ID: "child1", Names: []string{"/brave-browser"}, State: container.StateCreated, Labels: map[string]string{labelComposeProj: "brave"}},
			{ID: "vpn1", Names: []string{"/brave-vpn"}, State: container.StateCreated, Labels: map[string]string{labelComposeProj: "brave"}},
			{ID: "optout1", Names: []string{"/pinned-app"}, State: container.StateExited, Labels: map[string]string{labelArcaneUpdater: "false"}},
		},
		inspects: map[string]container.InspectResponse{
			"vpn1": {
				ID:         "vpn1",
				Image:      "sha256:old-vpn",
				State:      &container.State{Running: false},
				HostConfig: &container.HostConfig{},
				Config: &container.Config{
					Image:  "qmcgaw/gluetun:latest",
					Labels: map[string]string{labelComposeProj: "brave", labelComposeImage: "sha256:old-vpn"},
				},
			},
			"child1": {
				ID:         "child1",
				Image:      "sha256:same-browser",
				State:      &container.State{Running: false},
				HostConfig: &container.HostConfig{NetworkMode: "container:vpn1"},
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
	if len(fd.created) != 2 {
		t.Fatalf("expected 2 recreated containers, got %d (%v)", len(fd.created), res)
	}
	if fd.created[0].Name != "brave-vpn" || fd.created[1].Name != "brave-browser" {
		t.Fatalf("wrong order: %s then %s", fd.created[0].Name, fd.created[1].Name)
	}
	if got := fd.created[0].Config.Labels[labelComposeImage]; got != "sha256:new-vpn" {
		t.Fatalf("compose image label not updated: %q", got)
	}
	if got := string(fd.created[1].HostConfig.NetworkMode); got != "container:new-brave-vpn" {
		t.Fatalf("child NetworkMode not rewritten: %q", got)
	}
	if got := fd.created[1].Config.Hostname; got != "" {
		t.Fatalf("child Hostname must be cleared for container network mode, got %q", got)
	}
}

func TestUpdateStopped_AbortsIfContainerWakesDuringPull(t *testing.T) {
	fd := &fakeDocker{
		list: []container.Summary{
			{ID: "c1", Names: []string{"/actual-server"}, State: container.StateExited},
		},
		inspects: map[string]container.InspectResponse{
			"c1": {
				ID:     "c1",
				Image:  "sha256:old",
				State:  &container.State{Running: false},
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
			{ID: "c1", Names: []string{"/homebox"}, State: container.StateExited},
		},
		inspects: map[string]container.InspectResponse{
			"c1": {
				ID:     "c1",
				Image:  "sha256:old",
				State:  &container.State{Running: false},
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
			{ID: "c1", Names: []string{"/anon-app"}, State: container.StateExited},
			{ID: "c2", Names: []string{"/pinned-digest"}, State: container.StateExited},
		},
		inspects: map[string]container.InspectResponse{
			"c1": {
				ID:         "c1",
				Image:      "sha256:old",
				State:      &container.State{Running: false},
				HostConfig: &container.HostConfig{Binds: []string{"named-vol:/data"}},
				Mounts: []container.MountPoint{
					{Type: mount.TypeVolume, Name: "named-vol", Destination: "/data", RW: true},
					{Type: mount.TypeVolume, Name: "deadbeef1234", Destination: "/var/lib/app", RW: true},
				},
				Config: &container.Config{Image: "example/app:latest"},
			},
			"c2": {
				ID:     "c2",
				Image:  "sha256:abc",
				State:  &container.State{Running: false},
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
	if len(fd.created) != 1 || fd.created[0].Name != "anon-app" {
		t.Fatalf("expected only anon-app recreated, got %+v (res=%+v)", fd.created, res)
	}
	binds := fd.created[0].HostConfig.Binds
	if len(binds) != 2 || binds[0] != "named-vol:/data" || binds[1] != "deadbeef1234:/var/lib/app" {
		t.Fatalf("anonymous volume not preserved in Binds: %v", binds)
	}
}

func TestUpdateStopped_PullStreamErrorMultiNetAndStaleIDCleanup(t *testing.T) {
	oldID := "abcdef1234567890abcdef1234567890"
	shortID := oldID[:12]
	fd := &fakeDocker{
		list: []container.Summary{
			{ID: oldID, Names: []string{"/multi-net"}, State: container.StateExited},
			{ID: "badpull", Names: []string{"/rate-limited"}, State: container.StateExited},
		},
		inspects: map[string]container.InspectResponse{
			oldID: {
				ID:         oldID,
				Image:      "sha256:old",
				State:      &container.State{Running: false},
				HostConfig: &container.HostConfig{},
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
				ID:     "badpull",
				Image:  "sha256:old",
				State:  &container.State{Running: false},
				Config: &container.Config{Image: "example/limited:latest"},
			},
		},
		pulledIDs: map[string]string{
			"example/multi:latest":   "sha256:new",
			"example/limited:latest": "sha256:old",
		},
		pullErrs: map[string]error{
			"example/limited:latest": errors.New("toomanyrequests"),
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
	if got := fd.created[0].Config.Hostname; got != "" {
		t.Fatalf("stale shortID hostname not cleared: %q", got)
	}
	if len(fd.created[0].NetworkingConfig.EndpointsConfig) != 1 {
		t.Fatalf("expected 1 primary network in ContainerCreate, got %d", len(fd.created[0].NetworkingConfig.EndpointsConfig))
	}
	if got := fd.created[0].NetworkingConfig.EndpointsConfig["alpha"].Aliases; len(got) != 1 || got[0] != "multi-net" {
		t.Fatalf("stale shortID alias not stripped: %v", got)
	}
	if len(fd.connected) != 1 || fd.connected[0][0] != "beta" || fd.connected[0][1] != "new-multi-net" {
		t.Fatalf("extra network not connected: %v", fd.connected)
	}
}
