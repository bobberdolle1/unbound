// Package customlua handles the editable Windows profile, not bundled engine assets.
package customlua

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/arnodel/golua/parsing"
	"github.com/arnodel/golua/scanner"
	"unbound/engine/internal/configdir"
)

const (
	Profile  = "Custom Profile"
	fileName = "custom_profile.lua"
	maxBytes = 256 << 10
)

func Path() (string, error) {
	dir, err := configdir.GetConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, fileName), nil
}

func Read() ([]byte, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	return data, checkText(data)
}

func checkText(data []byte) error {
	if len(data) > maxBytes {
		return errors.New("Lua: размер файла превышает 256 КиБ")
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || bytes.HasPrefix(data, []byte("\x1bLua")) {
		return errors.New("Lua: нужен текст UTF-8, а не двоичный файл")
	}
	return nil
}

// Validate checks syntax without loading a Lua VM or executing user code.
func Validate(data []byte) error {
	if err := checkText(data); err != nil {
		return err
	}
	chunk, err := parsing.ParseChunk(scanner.New(fileName, data))
	if err != nil {
		var problem parsing.Error
		if errors.As(err, &problem) && problem.Got != nil {
			return fmt.Errorf("Lua: ошибка синтаксиса, строка %d, столбец %d", problem.Got.Line, problem.Got.Column)
		}
		return errors.New("Lua: не удалось разобрать скрипт")
	}
	if len(chunk.Stats) == 0 && len(chunk.Return) == 0 {
		return errors.New("Lua: добавьте код или выберите конструктор")
	}
	return nil
}

func LoadValidated() ([]byte, error) {
	data, err := Read()
	if os.IsNotExist(err) {
		return nil, errors.New("Custom Profile: сначала сохраните Lua в конструкторе")
	}
	if err != nil {
		return nil, err
	}
	if err = Validate(data); err != nil {
		return nil, err
	}
	return data, nil
}

// Stage creates a private copy for atomic replacement or for one child process.
// The caller owns the returned path.
func Stage(dir string, data []byte) (string, error) {
	file, err := os.CreateTemp(dir, ".custom-*.lua")
	if err != nil {
		return "", err
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}
