package web

import "embed"

// Assets contains all static frontend files served by the FreeHand web workbench.
//
//go:embed assets/*
var Assets embed.FS
