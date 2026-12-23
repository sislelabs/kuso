(("severity" IN ('warn','error') OR "type" = 'alert.fired' OR "type" = 'update.available' OR "type" LIKE 'security.%')
	AND "type" NOT IN ('build.succeeded', 'build.superseded')
	AND COALESCE(NULLIF("extra", '')::jsonb->>'state', '') <> 'resolved'
	AND NOT ("type" = 'alert.fired' AND CASE WHEN EXISTS (
		SELECT 1 FROM "NotificationEvent" r
		WHERE r."type" = 'alert.fired'
		  AND NULLIF(r."extra", '')::jsonb->>'rule_id' = COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'rule_id', CASE
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb->>'kind' = 'capacity.forecast' THEN
		  COALESCE('forecast:pvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'namespace') || '/' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc'),
		    'forecast:node:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'node') || ':disk')
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'queued' THEN 'builds:backlog'
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'pvc' THEN
		  COALESCE('dbpvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'namespace') || '/' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc'),
		    'pvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc') || ':full')
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'node' THEN 'node:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'node') || ':disk-pressure'
		WHEN "NotificationEvent"."title" LIKE '% Alert · Missing objects%' THEN 'missing-objects:' || split_part("NotificationEvent"."body", ' ', 1)
	END)
		  AND COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id"
		  AND r."project" IS NOT DISTINCT FROM "NotificationEvent"."project"
		  AND NULLIF(r."extra", '')::jsonb->>'state' = 'resolved'
		  AND COALESCE(NULLIF(r."extra", '')::jsonb->>'partial', '') = '')
	  THEN TRUE
	  ELSE COALESCE(NULLIF("extra", '')::jsonb->>'targets', '') <> ''
		AND NOT EXISTS (
			SELECT 1 FROM unnest(string_to_array(NULLIF("NotificationEvent"."extra", '')::jsonb->>'targets', ',')) AS tgt(name)
			WHERE NOT EXISTS (
				SELECT 1 FROM "NotificationEvent" p
				WHERE p."id" > "NotificationEvent"."id" AND p."type" = 'alert.fired'
				  AND NULLIF(p."extra", '')::jsonb->>'state' = 'resolved'
				  AND COALESCE(NULLIF(p."extra", '')::jsonb->>'targets', '') <> ''
				  AND NULLIF(p."extra", '')::jsonb->>'rule_id' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'rule_id'
				  AND tgt.name = ANY(string_to_array(NULLIF(p."extra", '')::jsonb->>'targets', ','))))
	  END)
	AND NOT EXISTS (
		SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."type" = CASE "NotificationEvent"."type"
		    WHEN 'pod.crashed' THEN 'pod.recovered'
		    WHEN 'uptime.down' THEN 'uptime.recovered'
		    WHEN 'node.unreachable' THEN 'node.recovered'
		    WHEN 'platform.unhealthy' THEN 'platform.recovered'
		    WHEN 'ingress.down' THEN 'platform.recovered'
		    WHEN 'alert.engine_degraded' THEN 'platform.recovered'
		  END
		  AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '')
		  AND r."id" > "NotificationEvent"."id"
		  AND r."project" IS NOT DISTINCT FROM "NotificationEvent"."project"
		  AND r."service" IS NOT DISTINCT FROM "NotificationEvent"."service"
		  AND (COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') = ''
		    OR COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', '') = ''
		    OR NULLIF(r."extra", '')::jsonb->>'env' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'env')
		  AND (r."type" <> 'node.recovered'
		    OR NULLIF(r."extra", '')::jsonb->>'node' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'node')
		  AND (r."type" <> 'platform.recovered'
		    OR NULLIF(r."extra", '')::jsonb->>'component' = CASE "NotificationEvent"."type"
		  WHEN 'platform.unhealthy' THEN NULLIF("NotificationEvent"."extra", '')::jsonb->>'component'
		  WHEN 'alert.engine_degraded' THEN CASE NULLIF("NotificationEvent"."extra", '')::jsonb->>'source'
		    WHEN 'rules' THEN 'alert engine (rules)' ELSE 'alert engine (Prometheus)' END
		  ELSE CASE NULLIF("NotificationEvent"."extra", '')::jsonb->>'source'
		    WHEN 'traffic stopped' THEN 'ingress traffic'
		    WHEN '5xx on every host' THEN 'ingress (5xx on every host)'
		    WHEN 'probe through Traefik' THEN 'ingress (Traefik)'
		    WHEN 'external path' THEN 'ingress (external path)'
		  END
		END))
	AND NOT CASE
	WHEN "type" IN ('build.failed', 'build.cancelled', 'security.deploy_blocked')
	  OR ("type" = 'run.failed' AND NULLIF("extra", '')::jsonb->>'kind' = 'release') THEN NOT EXISTS (SELECT 1 FROM unnest(string_to_array(COALESCE(NULLIF(NULLIF("NotificationEvent"."extra", '')::jsonb->>'envs', ''),
		NULLIF(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', ''), 'production'), ',')) AS failed(env) WHERE NOT (
		  EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'build.succeeded' AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '') AND COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') IN ('', failed.env)
		    AND NOT COALESCE(NULLIF(r."extra", '')::jsonb, '{}') ?| ARRAY['deployed', 'notDeployed'])
		  OR EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'build.succeeded' AND COALESCE(r."service", '') IN (COALESCE("NotificationEvent"."service", ''), '')
		    AND EXISTS (SELECT 1 FROM unnest(string_to_array(NULLIF(r."extra", '')::jsonb->>'deployed', ',')) AS dep(target)
		      WHERE split_part(dep.target, '/', 1) = "NotificationEvent"."service"
		        AND split_part(dep.target, '/', 2) = failed.env))))
	WHEN "type" = 'deploy.regressed' THEN NOT EXISTS (SELECT 1 FROM unnest(string_to_array(COALESCE(NULLIF(NULLIF("NotificationEvent"."extra", '')::jsonb->>'envs', ''),
		NULLIF(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', ''), 'production'), ',')) AS failed(env) WHERE NOT (
		  EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'build.succeeded' AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '') AND COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') IN ('', failed.env)
		    AND NOT COALESCE(NULLIF(r."extra", '')::jsonb, '{}') ?| ARRAY['deployed', 'notDeployed'])
		  OR EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'build.succeeded' AND COALESCE(r."service", '') IN (COALESCE("NotificationEvent"."service", ''), '')
		    AND EXISTS (SELECT 1 FROM unnest(string_to_array(NULLIF(r."extra", '')::jsonb->>'deployed', ',')) AS dep(target)
		      WHERE split_part(dep.target, '/', 1) = "NotificationEvent"."service"
		        AND split_part(dep.target, '/', 2) = failed.env))))
	  OR EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'deploy.rolledback' AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '') AND (COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') IN ('', COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', ''))
		OR COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', '') = ''))
	WHEN "type" = 'deps.failing' AND (CASE WHEN "NotificationEvent"."type" = 'deps.failing' THEN COALESCE(
		NULLIF("NotificationEvent"."extra", '')::jsonb->>'branch',
		CASE WHEN "NotificationEvent"."body" LIKE '% doesn''t build: %' THEN split_part("NotificationEvent"."body", ' ', 1) END) END) IS NOT NULL THEN "createdAt" < CURRENT_TIMESTAMP - INTERVAL '14 days'
	  OR EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'deps.failing' AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '') AND NULLIF(r."extra", '')::jsonb->>'branch' = (CASE WHEN "NotificationEvent"."type" = 'deps.failing' THEN COALESCE(
		NULLIF("NotificationEvent"."extra", '')::jsonb->>'branch',
		CASE WHEN "NotificationEvent"."body" LIKE '% doesn''t build: %' THEN split_part("NotificationEvent"."body", ' ', 1) END) END))
	WHEN "type" = 'deps.failing' THEN NOT EXISTS (SELECT 1 FROM unnest(string_to_array(COALESCE(NULLIF(NULLIF("NotificationEvent"."extra", '')::jsonb->>'envs', ''),
		NULLIF(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', ''), 'production'), ',')) AS failed(env) WHERE NOT (
		  EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'build.succeeded' AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '') AND COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') IN ('', failed.env)
		    AND NOT COALESCE(NULLIF(r."extra", '')::jsonb, '{}') ?| ARRAY['deployed', 'notDeployed'])
		  OR EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'build.succeeded' AND COALESCE(r."service", '') IN (COALESCE("NotificationEvent"."service", ''), '')
		    AND EXISTS (SELECT 1 FROM unnest(string_to_array(NULLIF(r."extra", '')::jsonb->>'deployed', ',')) AS dep(target)
		      WHERE split_part(dep.target, '/', 1) = "NotificationEvent"."service"
		        AND split_part(dep.target, '/', 2) = failed.env))))
	WHEN "type" = 'run.failed' THEN EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'run.succeeded' AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '') AND (COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') IN ('', COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', ''))
		OR COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', '') = '')
	  AND COALESCE(NULLIF(r."extra", '')::jsonb->>'command' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'command', TRUE))
	WHEN "type" = 'cron.failed' THEN EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'cron.failed' AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '') AND NULLIF(r."extra", '')::jsonb->>'state' = 'resolved'
	  AND NULLIF(r."extra", '')::jsonb->>'cron' = COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'cron', regexp_replace("NotificationEvent"."title", '^.*/', '')))
	WHEN "type" = 'backup.failed' THEN EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'backup.succeeded'
	  AND (NOT COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb, '{}') ? 'kind'
	    OR (COALESCE(NULLIF(r."extra", '')::jsonb, '{}') - 'job') @> (NULLIF("NotificationEvent"."extra", '')::jsonb - 'job')))
	WHEN "type" = 'security.vulnerabilities_found' THEN EXISTS (SELECT 1 FROM "NotificationEvent" r WHERE COALESCE(r."project", '') = '' AND r."type" = 'security.vulnerabilities_found'
	    AND COALESCE(r."service", '') = '' AND r."id" > "NotificationEvent"."id" AND NULLIF(r."extra", '')::jsonb ? 'digest')
	WHEN "type" = 'node.updates-available' THEN EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" = 'node.updates-available')
	WHEN "type" = 'node.updates-applied' THEN EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND r."type" IN ('node.updates-applied', 'node.recovered') AND r."severity" = 'info'
	  AND NULLIF(r."extra", '')::jsonb->>'node' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'node')
	WHEN "type" = 'alert.fired' THEN "createdAt" < CURRENT_TIMESTAMP - INTERVAL '7 days' AND COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'rule_id', CASE
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb->>'kind' = 'capacity.forecast' THEN
		  COALESCE('forecast:pvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'namespace') || '/' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc'),
		    'forecast:node:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'node') || ':disk')
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'queued' THEN 'builds:backlog'
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'pvc' THEN
		  COALESCE('dbpvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'namespace') || '/' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc'),
		    'pvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc') || ':full')
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'node' THEN 'node:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'node') || ':disk-pressure'
		WHEN "NotificationEvent"."title" LIKE '% Alert · Missing objects%' THEN 'missing-objects:' || split_part("NotificationEvent"."body", ' ', 1)
	END) IS NULL
	ELSE FALSE END)
