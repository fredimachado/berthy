//go:build windows

package agentclient

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"
)

func TestWriteConfigKeepsTryingWhileTheConfigIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "cli.json")
		const original = `{"projects":{"shop":{"environments":{"prod":{"url":"http://127.0.0.1:7710","token_env":"SHOP_PROD"}}}}}`
		if err := os.WriteFile(path, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		config, err := ReadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		prod := config.Projects["shop"].Environments["prod"]
		hold(t, path)
		if _, err := config.Put("shop", "test", Environment{URL: "http://127.0.0.1:7711", TokenEnv: "SHOP_TEST"}); err != nil {
			t.Fatal(err)
		}

		done := make(chan error, 1)
		go func() { done <- WriteConfig(path, config) }()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("WriteConfig returned before any retry: %v", err)
		default:
		}
		select {
		case err := <-done:
			if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				t.Fatalf("WriteConfig = %v, want ERROR_ACCESS_DENIED", err)
			}
		case <-time.After(time.Minute):
			t.Fatal("WriteConfig did not finish")
		}
		got, err := ReadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		envs := got.Projects["shop"].Environments
		if len(got.Projects) != 1 || len(envs) != 1 || envs["prod"] != prod {
			t.Errorf("config = %+v, want only the original shop/prod entry", got)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "cli.json" {
			t.Errorf("config directory = %v, want only cli.json", entries)
		}
	})
}

func hold(t *testing.T, path string) (release func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() {
		if err := windows.CloseHandle(handle); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(release)
	return release
}
