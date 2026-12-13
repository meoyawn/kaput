// Package api holds the contract the SDKs and other senders follow.
package api

import _ "embed"

// Document is the OpenAPI description of what a sender and a build's CI may call.
//
//go:embed openapi.yaml
var Document []byte
