package main

import "testing"

func TestServiceMirrorPreservesPinnedDigest(t *testing.T) {
	image := "docker.io/library/redis:8.2@sha256:abcdef"
	settings := BuildProxySettingsInput{Mode: "required", Rules: []BuildProxyRule{{Upstream: "docker.io", Mirror: "registry.example.com/proxy"}}}
	if got := mirroredServiceImage(image, settings); got != "registry.example.com/proxy/library/redis:8.2@sha256:abcdef" {
		t.Fatalf("mirror = %q", got)
	}
	if got := mirroredServiceImage("quay.io/example/nacos:1@sha256:abcd", settings); got != "" {
		t.Fatalf("unexpected proxy for unconfigured upstream: %q", got)
	}
	settings.Mode = "disabled"
	if got := mirroredServiceImage(image, settings); got != "" {
		t.Fatalf("unexpected proxy when disabled: %q", got)
	}
}
