package main

import "net/http"

// storageLayoutView is the read-only payload of GET /api/v1/storage/layout.
// It describes the unified base backup folder, the canonical platform roots and
// the friendly per-device alias dirs. GET never creates directories or aliases.
type storageLayoutView struct {
	BaseRoot         string            `json:"baseRoot"`
	XiaomiRoot       string            `json:"xiaomiRoot"`
	AppleRoot        string            `json:"appleRoot"`
	Platforms        map[string]string `json:"platforms"`
	Aliases          layoutAliasSet    `json:"aliases"`
	Warnings         []string          `json:"warnings"`
	LegacyXiaomiRoot bool              `json:"legacyXiaomiRoot,omitempty"`
}

func (a *App) storageLayoutView() storageLayoutView {
	v := storageLayoutView{
		Platforms: map[string]string{},
		Aliases:   emptyAliasSet(),
		Warnings:  []string{},
	}
	if a.storage == nil {
		return v
	}
	l := a.storage.EffectiveLayout()
	if l.BaseRoot == "" {
		return v
	}
	v.BaseRoot = l.BaseRoot
	v.XiaomiRoot = l.XiaomiRoot
	v.AppleRoot = l.AppleRoot
	v.Platforms["xiaomi"] = l.XiaomiRoot
	v.Platforms["apple"] = l.AppleRoot
	v.LegacyXiaomiRoot = l.LegacyXiaomiRoot
	v.Aliases = collectLayoutAliases(l)
	v.Warnings = a.storage.LayoutWarnings()
	if v.Warnings == nil {
		v.Warnings = []string{}
	}
	return v
}

func (a *App) handleStorageLayout(w http.ResponseWriter, r *http.Request) {
	if !a.allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	a.writeJSON(w, http.StatusOK, a.storageLayoutView())
}
