//go:build !darwin

package main

import _ "embed"

//go:embed appicon.png
var appIcon []byte
