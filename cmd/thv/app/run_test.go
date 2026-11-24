// SPDX-FileCopyrightText: Copyright 2025 Stacklok, Inc.
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/adrg/xdg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/stacklok/toolhive/pkg/container/runtime"
	runtimeMocks "github.com/stacklok/toolhive/pkg/container/runtime/mocks"
	"github.com/stacklok/toolhive/pkg/labels"
	"github.com/stacklok/toolhive/pkg/runner"
	"github.com/stacklok/toolhive/pkg/transport/types"
)

func TestDeriveRemoteName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		url      string
		expected string
		wantErr  bool
	}{
		{
			name:     "api.github.com should return github",
			url:      "https://api.github.com",
			expected: "github",
			wantErr:  false,
		},
		{
			name:     "github.com should return github",
			url:      "https://github.com",
			expected: "github",
			wantErr:  false,
		},
		{
			name:     "invalid URL should return error",
			url:      "not-a-url",
			expected: "",
			wantErr:  true,
		},
		{
			name:     "empty URL should return error",
			url:      "",
			expected: "",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := deriveRemoteName(tt.url)

			if tt.wantErr {
				if err == nil {
					t.Errorf("deriveRemoteName() expected error but got none")
				}
				return
			}

			if err != nil {
				t.Errorf("deriveRemoteName() unexpected error: %v", err)
				return
			}

			if got != tt.expected {
				t.Errorf("deriveRemoteName() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestPrepareImportedRunConfig(t *testing.T) {
	t.Parallel()

	t.Run("populates standard labels with actual basename, container name, port, and transport", func(t *testing.T) {
		t.Parallel()
		cfg := &runner.RunConfig{
			Name:          "foo",
			BaseName:      "foo",
			ContainerName: "foo-actual",
			Image:         "ghcr.io/example/mcp:latest",
			Transport:     types.TransportTypeStreamableHTTP,
			Port:          8080,
		}
		rt := stubTypedRuntime{rtType: runtime.TypeApple}
		require.NoError(t, prepareImportedRunConfig(cfg, rt))

		assert.Equal(t, "true", cfg.ContainerLabels[labels.LabelToolHive])
		assert.Equal(t, "foo-actual", cfg.ContainerLabels[labels.LabelName])
		assert.Equal(t, "foo", cfg.ContainerLabels[labels.LabelBaseName])
		assert.Equal(t, "streamable-http", cfg.ContainerLabels[labels.LabelTransport])
		assert.Equal(t, "8080", cfg.ContainerLabels[labels.LabelPort])
		assert.Equal(t, "apple", cfg.ContainerRuntime)
	})

	t.Run("does not pin remote workload to a container runtime", func(t *testing.T) {
		t.Parallel()
		cfg := &runner.RunConfig{
			Name:             "remote-mcp",
			BaseName:         "remote-mcp",
			RemoteURL:        "https://mcp.example.com/mcp",
			ContainerRuntime: "docker",
			Transport:        types.TransportTypeStreamableHTTP,
		}
		rt := stubTypedRuntime{rtType: runtime.TypeApple}
		require.NoError(t, prepareImportedRunConfig(cfg, rt))
		assert.Empty(t, cfg.ContainerRuntime)
	})

	t.Run("rejects reserved toolhive-auxiliary label in imported config", func(t *testing.T) {
		t.Parallel()
		cfg := &runner.RunConfig{
			Name:            "foo",
			BaseName:        "foo",
			Image:           "ghcr.io/example/mcp:latest",
			ContainerLabels: map[string]string{labels.LabelAuxiliary: "true"},
		}
		err := prepareImportedRunConfig(cfg, stubTypedRuntime{rtType: runtime.TypeApple})
		require.Error(t, err)
		assert.Contains(t, err.Error(), labels.LabelAuxiliary)
	})
}

type stubAtomicRollbackDeployer struct {
	runtime.Deployer
}

func (stubAtomicRollbackDeployer) HasAtomicDeployRollback() bool {
	return true
}

func TestShouldSkipForegroundCleanup(t *testing.T) {
	t.Parallel()

	setupErr := fmt.Errorf("%w: container already exists", runner.ErrWorkloadSetupFailed)
	otherErr := errors.New("transport exited")

	assert.True(t, shouldSkipForegroundCleanup(setupErr, stubAtomicRollbackDeployer{}),
		"atomic-rollback runtimes (Apple) must skip generic DeleteWorkloads cleanup on setup failure")
	assert.False(t, shouldSkipForegroundCleanup(setupErr, stubTypedRuntime{rtType: runtime.TypeDocker}),
		"Docker/Podman must keep foreground cleanup so post-creation setup failures do not leak containers")
	assert.False(t, shouldSkipForegroundCleanup(otherErr, stubAtomicRollbackDeployer{}),
		"post-setup exits must still run foreground cleanup")
	assert.False(t, shouldSkipForegroundCleanup(nil, stubAtomicRollbackDeployer{}))
}

func TestValidateImportedConfigContainerConflict(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("rejects container owned by a different workload", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		mockRT := runtimeMocks.NewMockRuntime(ctrl)
		mockRT.EXPECT().GetWorkloadInfo(gomock.Any(), "foo").Return(runtime.ContainerInfo{
			Name: "foo",
			Labels: map[string]string{
				labels.LabelToolHive: "true",
				labels.LabelBaseName: "bar",
			},
		}, nil)

		cfg := &runner.RunConfig{
			Name:          "foo",
			BaseName:      "foo",
			ContainerName: "foo",
		}
		err := validateImportedConfigContainerConflict(ctx, cfg, mockRT)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `belongs to workload "bar"`)
	})

	t.Run("rejects auxiliary container collision", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		mockRT := runtimeMocks.NewMockRuntime(ctrl)
		mockRT.EXPECT().GetWorkloadInfo(gomock.Any(), "inspector").Return(runtime.ContainerInfo{
			Name: "inspector",
			Labels: map[string]string{
				labels.LabelToolHive:  "true",
				labels.LabelAuxiliary: "true",
				labels.LabelBaseName:  "inspector",
			},
		}, nil)

		cfg := &runner.RunConfig{
			Name:          "inspector",
			BaseName:      "inspector",
			ContainerName: "inspector",
		}
		err := validateImportedConfigContainerConflict(ctx, cfg, mockRT)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "auxiliary")
	})

	t.Run("allows re-importing container owned by the same workload", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		mockRT := runtimeMocks.NewMockRuntime(ctrl)
		mockRT.EXPECT().GetWorkloadInfo(gomock.Any(), "foo").Return(runtime.ContainerInfo{
			Name: "foo",
			Labels: map[string]string{
				labels.LabelToolHive: "true",
				labels.LabelBaseName: "foo",
			},
		}, nil)

		cfg := &runner.RunConfig{
			Name:          "foo",
			BaseName:      "foo",
			ContainerName: "foo",
		}
		require.NoError(t, validateImportedConfigContainerConflict(ctx, cfg, mockRT))
	})

	t.Run("allows absent container", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		mockRT := runtimeMocks.NewMockRuntime(ctrl)
		mockRT.EXPECT().GetWorkloadInfo(gomock.Any(), "fresh").Return(runtime.ContainerInfo{}, runtime.ErrWorkloadNotFound)

		cfg := &runner.RunConfig{
			Name:          "fresh",
			BaseName:      "fresh",
			ContainerName: "fresh",
		}
		require.NoError(t, validateImportedConfigContainerConflict(ctx, cfg, mockRT))
	})

	t.Run("rejects importing a different container ID for an existing basename in runtime", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		mockRT := runtimeMocks.NewMockRuntime(ctrl)
		gomock.InOrder(
			mockRT.EXPECT().GetWorkloadInfo(gomock.Any(), "foo-new").Return(runtime.ContainerInfo{}, runtime.ErrWorkloadNotFound),
			mockRT.EXPECT().GetWorkloadInfo(gomock.Any(), "bar").Return(runtime.ContainerInfo{
				Name: "foo",
				Labels: map[string]string{
					labels.LabelToolHive: "true",
					labels.LabelBaseName: "bar",
				},
			}, nil),
		)

		cfg := &runner.RunConfig{
			Name:          "bar",
			BaseName:      "bar",
			ContainerName: "foo-new",
		}
		err := validateImportedConfigContainerConflict(ctx, cfg, mockRT)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `already has container "foo"`)
	})
}

//nolint:paralleltest // t.Setenv mutates process-wide XDG directories
func TestValidateAndRestoreImportedSavedState(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmpDir, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpDir, "data"))
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	ctx := context.Background()
	existing := &runner.RunConfig{
		SchemaVersion:    runner.CurrentSchemaVersion,
		Name:             "bar",
		BaseName:         "bar",
		ContainerName:    "foo",
		ContainerRuntime: "apple",
		Transport:        types.TransportTypeStdio,
	}
	require.NoError(t, existing.SaveState(ctx))

	// Reject overwriting saved bar (container "foo") with a different container ID "foo-new".
	_, _, err := validateImportedSavedState(ctx, &runner.RunConfig{
		Name:          "bar",
		BaseName:      "bar",
		ContainerName: "foo-new",
	}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `already owns container "foo"`)

	// Snapshot + restore preserves original saved config after a failed re-import.
	prevBytes, hadPrev, err := validateImportedSavedState(ctx, &runner.RunConfig{
		Name:          "bar",
		BaseName:      "bar",
		ContainerName: "foo",
	}, nil)
	require.NoError(t, err)
	require.True(t, hadPrev)

	overwritten := &runner.RunConfig{
		SchemaVersion:    runner.CurrentSchemaVersion,
		Name:             "bar",
		BaseName:         "bar",
		ContainerName:    "foo",
		ContainerRuntime: "apple",
		Image:            "ghcr.io/example/broken:latest",
		Transport:        types.TransportTypeStdio,
	}
	require.NoError(t, overwritten.SaveState(ctx))
	restoreImportedRunConfigState(ctx, "bar", prevBytes, hadPrev)

	restored, err := runner.LoadState(ctx, "bar")
	require.NoError(t, err)
	assert.Empty(t, restored.Image, "failed re-import must restore previous saved configuration")

	// Failed fresh import removes the newly written saved state.
	fresh := &runner.RunConfig{
		SchemaVersion: runner.CurrentSchemaVersion,
		Name:          "fresh-failed",
		BaseName:      "fresh-failed",
		ContainerName: "fresh-failed",
		Transport:     types.TransportTypeStdio,
	}
	require.NoError(t, fresh.SaveState(ctx))
	restoreImportedRunConfigState(ctx, "fresh-failed", nil, false)
	_, err = runner.LoadState(ctx, "fresh-failed")
	assert.Error(t, err, "failed fresh import must remove newly written state")
}
