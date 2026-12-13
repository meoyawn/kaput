package store

import (
	"fmt"
	"slices"
	"strings"
)

// Platform is what a sender runs on.
type Platform struct{ value string }

var platforms = []string{"macos", "windows", "linux", "ios", "android", "web"}

// PlatformWeb is a browser, whose system its user agent says.
func PlatformWeb() Platform { return Platform{"web"} }

func (p Platform) String() string { return p.value }

// MarshalText writes the platform's name.
func (p Platform) MarshalText() ([]byte, error) { return []byte(p.value), nil }

// NewPlatformFromValue parses a platform.
func NewPlatformFromValue(value string) (Platform, error) {
	if !slices.Contains(platforms, value) {
		return Platform{}, fmt.Errorf("platform %q is none of %s", value, strings.Join(platforms, ", "))
	}
	return Platform{value}, nil
}

// Kind is what sort of fault a report tells of.
type Kind struct{ value string }

const (
	kindError = "error"
	kindCrash = "crash"
	kindHang  = "hang"
)

// KindError is an error the program's own code ran into and lived through.
func KindError() Kind { return Kind{kindError} }

func (k Kind) String() string { return k.value }

// MarshalText writes the kind's name.
func (k Kind) MarshalText() ([]byte, error) { return []byte(k.value), nil }

// NewKindFromValue parses a kind; none given is an error.
func NewKindFromValue(value string) (Kind, error) {
	switch value {
	case "":
		return KindError(), nil
	case kindError, kindCrash, kindHang:
		return Kind{value}, nil
	default:
		return Kind{}, fmt.Errorf("kind %q is none of %s, %s, %s", value, kindError, kindCrash, kindHang)
	}
}

// MarshalText writes the state's name.
func (s State) MarshalText() ([]byte, error) { return []byte(s.value), nil }

// MarshalText writes the scope's name.
func (s Scope) MarshalText() ([]byte, error) { return []byte(s.value), nil }
