// Package web contains embedded static and template assets.
package web

import "embed"

// Static contains embedded browser assets.
//
//go:embed static/*
var Static embed.FS

// Templates contains embedded HTML templates.
//
//go:embed templates/*.html templates/pages/*.html
var Templates embed.FS
