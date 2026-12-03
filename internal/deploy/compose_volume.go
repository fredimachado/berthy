package deploy

import (
	"maps"
	"path/filepath"
	"strings"

	"berthy/internal/engine"
)

// Compose (v5.5.1 reconcileVolumes, v2.38.2 ensureVolume) records the hash of a volume's configuration (name, driver,
// driver_opts, external and labels) in the com.docker.compose.config-hash label when it creates the volume, and never
// changes an existing volume. When the file's configuration no longer matches, up asks whether to recreate the volume,
// which loses its data; with no terminal it takes the empty answer as no, keeps the volume and exits 0. A deploy would
// then record a release whose volume configuration Docker does not hold, so the plan refuses it.

// composeLabelPrefix starts the labels Compose writes on what it creates. They are not the user's configuration.
const composeLabelPrefix = "com.docker.compose."

// composeVolumeDiverged reports whether Compose would keep an existing volume whose configuration differs from want.
// Compose compares only a volume that carries its config-hash label and, in v5.5.1, belongs to this project: never one
// berthy restore, a person or another tool created. The values are compared instead of Compose's hash: the driver ("" is
// local), the driver options and the labels other than Compose's own. A volume with the same values matches whatever
// its hash label says, since its configuration is the file's.
func composeVolumeDiverged(project string, want composeConfigVolume, live engine.VolumeInfo) bool {
	if live.Labels[composeLabelPrefix+"config-hash"] == "" || live.Labels[composeLabelPrefix+"project"] != project {
		return false
	}
	return !sameDriver(volumeDriver(want.Driver), volumeDriver(live.Driver)) || !maps.Equal(unescapeConfig(want.DriverOpts), live.Options) ||
		!maps.Equal(userLabels(unescapeConfig(want.Labels)), userLabels(live.Labels))
}

// sameDriver reports whether Docker's driver live is the driver want the file names. Docker reports a managed plugin the
// file names without a tag (rclone) as NAME:latest, while Compose keeps the name as written; another tag or plugin
// differs.
func sameDriver(want, live string) bool {
	if live == want {
		return true
	}
	untagged := !strings.Contains(want[strings.LastIndex(want, "/")+1:], ":")
	return untagged && live == want+":latest"
}

// unescapeConfig undoes the escaping `compose config` applies to its output: it writes each literal $ of a label or
// driver option, key or value, as $$ (Compose v5.5.1 prints "USD $$5" for the label Docker holds as "USD $5"). Each $$
// becomes one $, so the values read as Compose passed them to Docker.
func unescapeConfig(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[strings.ReplaceAll(k, "$$", "$")] = strings.ReplaceAll(v, "$$", "$")
	}
	return out
}

// composeStagedAt returns values with the staging directory stage replaced by dir wherever it appears as a path: at the
// end of a value or before a path separator. The Compose runner gives each run its own directory as
// --project-directory and as HOME, so `compose config` in a plan's staging directory renders a relative bind device
// (device: ./x) and any ${HOME} in a label or driver option under stage, while up runs in the project's own directory
// dir and passes those values resolved there to Docker. Keys are not interpolated and are left alone; values is not
// changed.
func composeStagedAt(values map[string]string, stage, dir string) map[string]string {
	if stage == "" {
		return values
	}
	var out map[string]string
	for k, v := range values {
		if moved := replaceStaged(v, stage, dir); moved != v {
			if out == nil {
				out = maps.Clone(values)
			}
			out[k] = moved
		}
	}
	if out == nil {
		return values
	}
	return out
}

// replaceStaged replaces each occurrence of stage in v that ends the value or is followed by a path separator, so a
// sibling such as stage+"0" is left alone.
func replaceStaged(v, stage, dir string) string {
	var b strings.Builder
	for {
		i := strings.Index(v, stage)
		if i < 0 {
			b.WriteString(v)
			return b.String()
		}
		end := i + len(stage)
		b.WriteString(v[:i])
		if end == len(v) || v[end] == '/' || v[end] == filepath.Separator {
			b.WriteString(dir)
		} else {
			b.WriteString(stage)
		}
		v = v[end:]
	}
}

// volumeDriver is a volume's driver, local when none is named, as Docker and Compose's hash both take it.
func volumeDriver(driver string) string {
	if driver == "" {
		return "local"
	}
	return driver
}

// userLabels returns labels without Compose's own.
func userLabels(labels map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range labels {
		if !strings.HasPrefix(k, composeLabelPrefix) {
			out[k] = v
		}
	}
	return out
}

// composeVolumeBlocker refuses a deploy that would change the configuration of the existing volume with Compose key key.
// It names the key only: a label or option value can hold a secret.
func composeVolumeBlocker(key string) string {
	return "volume " + key + " keeps its existing configuration: Compose does not change an existing volume, and recreating it would lose its data; restore its driver, options and labels in the file, or give the volume a new name"
}
