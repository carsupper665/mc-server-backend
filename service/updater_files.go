package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Keep the filename and JSON field names compatible with running launchers.
const updateStateFile = "update-state.json"

type updateState struct {
	InstalledVersion string `json:"installed_version"`
	BadVersion       string `json:"bad_version"`
	BackupFile       string `json:"backup_file"`
}

func (s updateState) skips(tag string) bool {
	return strings.EqualFold(tag, s.InstalledVersion) || strings.EqualFold(tag, s.BadVersion)
}

func validBackupFilename(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name
}

func readUpdateState(executable string) (state updateState, err error) {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(executable), updateStateFile))
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	err = json.Unmarshal(data, &state)
	return state, err
}

func (s updateState) save(executable string) error {
	dir := filepath.Dir(executable)
	file, err := os.CreateTemp(dir, "update-state-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(s)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, updateStateFile))
}

func swapExecutable(executable, replacement string) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(executable), "main-*.bk")
	if err != nil {
		return "", err
	}
	backup := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(backup)
		return "", err
	}
	if err := os.Rename(executable, backup); err != nil {
		_ = os.Remove(backup)
		return "", fmt.Errorf("back up executable: %w", err)
	}
	if err := os.Rename(replacement, executable); err != nil {
		return "", errors.Join(fmt.Errorf("replace executable: %w", err), os.Rename(backup, executable))
	}
	return backup, nil
}

func applyUpdate(executable, replacement, tag string, state updateState) error {
	backup, err := swapExecutable(executable, replacement)
	if err != nil {
		return err
	}
	previousBackup := state.BackupFile
	state.InstalledVersion, state.BackupFile = tag, filepath.Base(backup)
	if err := state.save(executable); err != nil {
		return errors.Join(fmt.Errorf("save update state: %w", err), os.Rename(backup, executable))
	}
	if validBackupFilename(previousBackup) && strings.EqualFold(filepath.Ext(previousBackup), ".bk") {
		_ = os.Remove(filepath.Join(filepath.Dir(executable), previousBackup))
	}
	return nil
}

func rollbackUpdate(executable string) error {
	state, err := readUpdateState(executable)
	if err != nil {
		return err
	}
	if state.InstalledVersion == "" || !validBackupFilename(state.BackupFile) {
		return errors.New("no valid update backup in state")
	}
	backup := filepath.Join(filepath.Dir(executable), state.BackupFile)
	state.BadVersion, state.InstalledVersion, state.BackupFile = state.InstalledVersion, "", ""
	if err := state.save(executable); err != nil {
		return err
	}
	if _, statErr := os.Stat(executable); os.IsNotExist(statErr) {
		err = os.Rename(backup, executable)
	} else {
		_, err = swapExecutable(executable, backup)
	}
	if err != nil {
		return fmt.Errorf("restore backup %s: %w", backup, err)
	}
	return nil
}
