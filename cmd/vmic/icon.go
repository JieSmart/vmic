package main

import _ "embed"

// appIconPNG is the 256×256 macOS Dock icon PNG embedded so unpackaged dev
// runs (`go run` / `mygo dev`) display the same Liquid Glass icon as the
// packaged .app bundle.
//
//go:embed appicon.png
var appIconPNG []byte
