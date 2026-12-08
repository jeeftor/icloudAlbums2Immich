package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jeeftor/icloudAlbums2Immich/internal/syncapp"
	"github.com/spf13/cobra"
)

var version = "dev"

// command wires the CLI commands to the shared engine.
func command(logger *slog.Logger) *cobra.Command {
	var file, id string
	var preview bool
	root := &cobra.Command{Use: "icloudAlbums2Immich", Short: "Sync public iCloud Shared Albums to Immich", Version: version, SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().StringVar(&file, "config", "", "path to YAML configuration")
	sync := &cobra.Command{Use: "sync", Short: "Sync configured albums once", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := syncapp.LoadConfig(file)
		if err != nil {
			return err
		}
		results, err := syncapp.NewEngine(cfg, logger).Run(cmd.Context(), id, preview)
		for _, r := range results {
			logger.Info("album result", "album", r.AlbumID, "preview", preview, "photos", r.Photos, "videos", r.Videos,
				"live_photos", r.LivePhotos, "missing_motion", r.MissingMotion, "uploaded", r.Uploaded, "reused", r.Reused,
				"attached", r.Attached, "detached", r.Detached, "planned", r.Planned, "error", r.Error)
			if rename := r.AlbumRename; rename != nil {
				logger.Info("planned Immich album rename", "album", r.AlbumID, "from", rename.From, "to", rename.To)
			}
			if backlink := r.AlbumBacklink; backlink != nil {
				logger.Info("planned Immich album backlink", "album", r.AlbumID, "url", backlink.URL)
			}
			for _, warning := range r.Warnings {
				logger.Warn(warning, "album", r.AlbumID)
			}
		}
		return err
	}}
	sync.Flags().StringVar(&id, "album", "", "configured album ID")
	sync.Flags().BoolVar(&preview, "dry-run", false, "preview without applying or saving changes")
	root.AddCommand(sync, &cobra.Command{Use: "serve", Short: "Serve the dashboard and scheduled syncs", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		engine, err := syncapp.NewDashboardEngine(file, logger)
		if err != nil {
			return err
		}
		return engine.Serve(cmd.Context(), version)
	}})
	return root
}

// main runs the selected command with process signal cancellation.
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := command(logger).ExecuteContext(ctx); err != nil {
		logger.Error("command failed", "error", err)
		os.Exit(1)
	}
}
