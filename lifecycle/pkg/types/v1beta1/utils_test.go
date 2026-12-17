// Copyright 2026 sealos.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package v1beta1

import "testing"

func TestGetVIPFallsBackWhenRootfsDoesNotDeclareVIP(t *testing.T) {
	cluster := &Cluster{Status: ClusterStatus{Mounts: []MountImage{{
		Type:   RootfsImage,
		Labels: map[string]string{},
	}}}}
	if got, want := cluster.GetVIP(), defaultVIP; got != want {
		t.Fatalf("GetVIP() = %q, want %q", got, want)
	}
}

func TestGetLvscareImageFallsBackWhenRootfsDoesNotDeclareImage(t *testing.T) {
	cluster := &Cluster{Status: ClusterStatus{Mounts: []MountImage{{
		Type:   RootfsImage,
		Labels: map[string]string{},
	}}}}
	if got, want := cluster.GetLvscareImage(), DefaultLvsCareImage; got != want {
		t.Fatalf("GetLvscareImage() = %q, want %q", got, want)
	}

	// A rootfs image can render the image reference from its environment.
	const tmpl = "${registryDomain}:${registryPort}/sealos/lvscare:v1"
	cluster.Status.Mounts[0].Labels[ImageKubeLvscareImageKey] = tmpl
	cluster.Status.Mounts[0].Env = map[string]string{
		"registryDomain": "sealos.hub",
		"registryPort":   "5000",
	}
	if got, want := cluster.GetLvscareImage(), "sealos.hub:5000/sealos/lvscare:v1"; got != want {
		t.Fatalf("GetLvscareImage() = %q, want %q", got, want)
	}
}
