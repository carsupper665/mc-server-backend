package service

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var updateVersionPattern = regexp.MustCompile(`^[vV]([0-9]+)\.([0-9]+)\.([0-9]+)(-beta-([0-9]+)\.([0-9]+)(?:r([0-9]+))?)?$`)
var errInvalidUpdateVersion = errors.New("invalid update version")

func updateVersionParts(tag string) ([7]string, error) {
	match := updateVersionPattern.FindStringSubmatch(tag)
	if match == nil {
		return [7]string{}, fmt.Errorf("%w: %q", errInvalidUpdateVersion, tag)
	}
	parts := [7]string{match[1], match[2], match[3], "", match[5], match[6], match[7]}
	if match[4] == "" {
		parts[3] = "1"
	}
	for i, part := range parts {
		parts[i] = strings.TrimLeft(part, "0")
	}
	return parts, nil
}

func requireNewerRelease(online, local string) error {
	release, err := updateVersionParts(online)
	if err != nil {
		return err
	}
	current, err := updateVersionParts(local)
	if err != nil {
		return err
	}
	for i, part := range release {
		other := current[i]
		if part == other {
			continue
		}
		if len(part) > len(other) || (len(part) == len(other) && part > other) {
			return nil
		}
		break
	}
	return ErrAlreadyLatest
}
