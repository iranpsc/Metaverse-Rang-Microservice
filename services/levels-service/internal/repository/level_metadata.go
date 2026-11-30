package repository

import (
	"context"
	"database/sql"
	"strings"

	pb "metarang/shared/pb/levels"
)

func (r *LevelRepository) GetLevelMetadata(ctx context.Context, ids []uint64) ([]*pb.LevelMetadata, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	query := `
		SELECT l.id, l.slug, CAST(l.score AS UNSIGNED),
		       g.id, COALESCE(g.name, ''), COALESCE(g.description, ''), COALESCE(g.thread, ''),
		       COALESCE(g.points, 0), COALESCE(g.volume, ''), COALESCE(g.color, ''),
		       COALESCE(g.has_animation, 0), COALESCE(g.lines, 0), COALESCE(g.png_file, ''),
		       COALESCE(g.fbx_file, ''), COALESCE(g.encryption, 0), COALESCE(g.designer, '')
		FROM levels l
		LEFT JOIN level_gems g ON g.id = (
			SELECT id FROM level_gems WHERE level_id = l.id ORDER BY id LIMIT 1
		)
		WHERE l.id IN (` + strings.Repeat("?,", len(ids)-1) + "?)"
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var levels []*pb.LevelMetadata
	for rows.Next() {
		var level pb.LevelMetadata
		var gem pb.LevelGem
		var gemID sql.Null[uint64]
		if err := rows.Scan(&level.Id, &level.Slug, &level.Score, &gemID, &gem.Name, &gem.Description,
			&gem.Thread, &gem.Points, &gem.Volume, &gem.Color, &gem.HasAnimation, &gem.Lines,
			&gem.PngFile, &gem.FbxFile, &gem.Encryption, &gem.Designer); err != nil {
			return nil, err
		}
		if gemID.Valid {
			gem.Id, gem.LevelId = gemID.V, level.Id
			level.Gem = &gem
		}
		levels = append(levels, &level)
	}
	return levels, rows.Err()
}
