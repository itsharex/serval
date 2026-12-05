//go:build windows

package serial

import (
	"errors"
	"slices"
	"testing"
)

func TestSortCOMPorts(t *testing.T) {
	got := []string{"COM10", "COM2", "COM1", "COM20", "COM3"}
	sortPortNames(got)
	want := []string{"COM1", "COM2", "COM3", "COM10", "COM20"}
	if !slices.Equal(got, want) {
		t.Fatalf("sortPortNames = %v, want %v", got, want)
	}
}

func TestOpenMissingPortReturnsErrNotFound(t *testing.T) {
	_, err := Open(DefaultConfig("COM254"))
	if err == nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for nonexistent port, got %v", err)
	}
}

func TestOpenInvalidConfigReturnsErrInvalidConfig(t *testing.T) {
	if _, err := Open(Config{Name: "COM3", BaudRate: 9600, DataBits: 9}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
}
