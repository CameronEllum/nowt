package web

import "embed"

// Assets contains all static frontend files served by the Nowt web workbench.
//
//go:embed assets/*
var Assets embed.FS
