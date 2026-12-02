// Package packs embeds the default shamela-engine pack manifest.
package packs

import _ "embed"

// DefaultManifestJSON holds the embedded packs/manifest.json payload.
//
//go:embed manifest.json
var DefaultManifestJSON []byte
