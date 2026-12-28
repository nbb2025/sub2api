package repository

import (
	"context"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// One snapshot on the configuration tables only. xmin tracks edits to config
// rows, including multiple edits within a second. For accounts use only fields
// affecting discovery: last_used_at and token refreshes are high-frequency.
const catalogRevisionSQL = `
WITH member AS (
  SELECT ag.group_id, string_agg(md5(jsonb_build_array(
    a.id,a.platform,a.type,a.status,a.schedulable,
    a.credentials->'model_mapping', a.extra->'mixed_scheduling',
    a.extra->'openai_passthrough', a.extra->'openai_oauth_passthrough',
    a.extra->'openai_passthrough_model_filter', a.extra->'anthropic_passthrough'
  )::text || COALESCE((a.extra->'video_lt_hidden_models')::text,'')), ',' ORDER BY a.id) AS digest
  FROM account_groups ag JOIN accounts a ON a.id=ag.account_id
  WHERE a.deleted_at IS NULL GROUP BY ag.group_id
), revisions AS (
  SELECT g.id, jsonb_build_object(
    'revision', md5(concat_ws(':',g.xmin::text,member.digest,cg.channel_id,c.xmin::text)),
    'name',g.name,'platform',g.platform,'rate_multiplier',g.rate_multiplier
  ) AS info
  FROM groups g LEFT JOIN member ON g.id=member.group_id
  LEFT JOIN channel_groups cg ON cg.group_id=g.id
  LEFT JOIN channels c ON c.id=cg.channel_id
  WHERE g.deleted_at IS NULL
)
SELECT COALESCE((SELECT jsonb_object_agg(id,info) FROM revisions),'{}'::jsonb),
 md5(concat_ws('|',
    (SELECT string_agg(id||':'||xmin::text,',' ORDER BY id) FROM channels),
    (SELECT string_agg(id||':'||xmin::text,',' ORDER BY id) FROM channel_groups),
    (SELECT string_agg(id||':'||xmin::text,',' ORDER BY id) FROM channel_model_pricing),
    (SELECT string_agg(id||':'||xmin::text,',' ORDER BY id) FROM channel_pricing_intervals)
 ))`

func (r *channelRepository) CatalogRevision(ctx context.Context) (*service.CatalogRevision, error) {
	var data []byte
	var revision service.CatalogRevision
	if err := r.db.QueryRowContext(ctx, catalogRevisionSQL).Scan(&data, &revision.Channels); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &revision.Groups); err != nil {
		return nil, err
	}
	return &revision, nil
}
