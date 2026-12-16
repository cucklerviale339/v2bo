package postgres

// Kept with the address schema so catalog reads and subscription dispatch never
// depend on an administrator having opened the new page first.
var DispatchInvestigationSchema = append([]string{
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_settings(id INTEGER PRIMARY KEY CHECK(id=1),enabled BOOLEAN NOT NULL DEFAULT FALSE,armed_at BIGINT NOT NULL DEFAULT 0,revision BIGINT NOT NULL DEFAULT 1,entry_window_minutes INTEGER NOT NULL DEFAULT 20 CHECK(entry_window_minutes BETWEEN 1 AND 10080),global_window_minutes INTEGER NOT NULL DEFAULT 60 CHECK(global_window_minutes BETWEEN 1 AND 10080),global_max INTEGER NOT NULL DEFAULT 3 CHECK(global_max BETWEEN 1 AND 100))`,
	`INSERT INTO v2_dispatch_investigation_settings(id) VALUES(1) ON CONFLICT DO NOTHING`,
	`ALTER TABLE v2_dispatch_investigation_settings ADD COLUMN IF NOT EXISTS scope TEXT NOT NULL DEFAULT 'all' CHECK(scope IN('all','multi_range'))`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_group(id BIGSERIAL PRIMARY KEY,root_id BIGINT NOT NULL DEFAULT 0,parent_id BIGINT NOT NULL DEFAULT 0,legacy_root_id BIGINT NOT NULL DEFAULT 0,name TEXT NOT NULL,kind TEXT NOT NULL CHECK(kind IN('candidate','observation','confirmed','recent')),host TEXT NOT NULL,monitor_id BIGINT NOT NULL,active BOOLEAN NOT NULL DEFAULT TRUE,manual_only BOOLEAN NOT NULL DEFAULT FALSE,revision BIGINT NOT NULL DEFAULT 1,generation BIGINT NOT NULL DEFAULT 1,epoch_at BIGINT NOT NULL,ready_at BIGINT NOT NULL DEFAULT 0,config_key TEXT NOT NULL DEFAULT '',reason TEXT NOT NULL DEFAULT '',no_pull_count INTEGER NOT NULL DEFAULT 0,created_at BIGINT NOT NULL)`,
	`DO $$ BEGIN IF EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='v2_dispatch_investigation_group'::regclass AND conname='v2_dispatch_investigation_group_kind_check' AND pg_get_constraintdef(oid) NOT LIKE '%recent%') THEN ALTER TABLE v2_dispatch_investigation_group DROP CONSTRAINT v2_dispatch_investigation_group_kind_check; ALTER TABLE v2_dispatch_investigation_group ADD CONSTRAINT v2_dispatch_investigation_group_kind_check CHECK(kind IN('candidate','observation','confirmed','recent')); END IF; END $$`,
	`CREATE INDEX IF NOT EXISTS idx_dispatch_investigation_live ON v2_dispatch_investigation_group(active,monitor_id)`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_confirmation(group_id BIGINT PRIMARY KEY REFERENCES v2_dispatch_investigation_group(id),generation BIGINT NOT NULL,confirmed_at BIGINT NOT NULL)`,
	// Episode facts survive history retention and service restart without changing receipts.
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_incident(group_id BIGINT NOT NULL REFERENCES v2_dispatch_investigation_group(id),generation BIGINT NOT NULL,probe_id BIGINT NOT NULL,version BIGINT NOT NULL,first_failure_at BIGINT NOT NULL,last_success_at BIGINT NOT NULL,baseline BOOLEAN NOT NULL,uncertain BOOLEAN NOT NULL,sequence BIGINT NOT NULL,reported_at BIGINT NOT NULL,PRIMARY KEY(group_id,generation,probe_id,version))`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_member(root_id BIGINT NOT NULL,origin_host TEXT NOT NULL,user_id BIGINT NOT NULL,group_id BIGINT NOT NULL REFERENCES v2_dispatch_investigation_group(id),PRIMARY KEY(root_id,origin_host,user_id))`,
	`CREATE INDEX IF NOT EXISTS idx_dispatch_investigation_member_group ON v2_dispatch_investigation_member(group_id,user_id)`,
	`CREATE INDEX IF NOT EXISTS idx_dispatch_investigation_member_user ON v2_dispatch_investigation_member(user_id,origin_host)`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_delivery(group_id BIGINT NOT NULL,generation BIGINT NOT NULL,user_id BIGINT NOT NULL,delivered_at BIGINT NOT NULL,PRIMARY KEY(group_id,generation,user_id,delivered_at))`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_dispatch_investigation_delivery_user ON v2_dispatch_investigation_delivery(group_id,generation,user_id)`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_delivery_recent(group_id BIGINT NOT NULL,generation BIGINT NOT NULL,user_id BIGINT NOT NULL,delivered_at BIGINT NOT NULL,PRIMARY KEY(group_id,generation,user_id,delivered_at))`,
	`ALTER TABLE v2_dispatch_investigation_settings ADD COLUMN IF NOT EXISTS recent_receipts_started_at BIGINT NOT NULL DEFAULT 0`,
	// Old receipts only contain the first pull. Start a complete observation
	// round once, preserving all memberships, assignments, switches and limits.
	`WITH upgraded AS (UPDATE v2_dispatch_investigation_settings SET recent_receipts_started_at=EXTRACT(EPOCH FROM clock_timestamp())::bigint WHERE id=1 AND recent_receipts_started_at=0 RETURNING recent_receipts_started_at) UPDATE v2_dispatch_investigation_group SET generation=generation+1,epoch_at=upgraded.recent_receipts_started_at,ready_at=0,revision=revision+1,reason='开始记录120分钟拉取证据，等待入口确认正常' FROM upgraded WHERE active AND NOT manual_only`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_event(id BIGSERIAL PRIMARY KEY,root_id BIGINT NOT NULL,group_id BIGINT NOT NULL,kind TEXT NOT NULL,first_failure_at BIGINT NOT NULL DEFAULT 0,created_at BIGINT NOT NULL,payload JSONB NOT NULL)`,
	`ALTER TABLE v2_dispatch_investigation_event ADD COLUMN IF NOT EXISTS risk_payload JSONB`,
	`CREATE INDEX IF NOT EXISTS idx_dispatch_investigation_event_time ON v2_dispatch_investigation_event(created_at DESC,id DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_dispatch_investigation_event_family ON v2_dispatch_investigation_event(root_id,created_at DESC)`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_health(id INTEGER PRIMARY KEY CHECK(id=1),delivery_failure_at BIGINT NOT NULL DEFAULT 0)`,
	`INSERT INTO v2_dispatch_investigation_health(id) VALUES(1) ON CONFLICT DO NOTHING`,
	// Opt-in lifecycle: existing installations keep their current dispatch until
	// the administrator enables it. Retained evidence is imported by the worker,
	// never by inferring health from an old group creation date.
	`ALTER TABLE v2_dispatch_investigation_settings ADD COLUMN IF NOT EXISTS lifecycle_enabled BOOLEAN NOT NULL DEFAULT FALSE, ADD COLUMN IF NOT EXISTS lifecycle_started_at BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE v2_dispatch_investigation_settings ADD COLUMN IF NOT EXISTS promotion_paused BOOLEAN NOT NULL DEFAULT FALSE`,
	`ALTER TABLE v2_dispatch_investigation_settings ADD COLUMN IF NOT EXISTS promotion_observation_only BOOLEAN NOT NULL DEFAULT FALSE`,
	`ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS route_scope TEXT NOT NULL DEFAULT 'business' CHECK(route_scope IN('business','global')), ADD COLUMN IF NOT EXISTS lifecycle_role TEXT NOT NULL DEFAULT 'ordinary' CHECK(lifecycle_role IN('ordinary','whitelist','review')), ADD COLUMN IF NOT EXISTS normal_since BIGINT NOT NULL DEFAULT 0, ADD COLUMN IF NOT EXISTS normal_checkpoints JSONB NOT NULL DEFAULT '{}', ADD COLUMN IF NOT EXISTS policy TEXT NOT NULL DEFAULT 'smart' CHECK(policy IN('smart','failover','fixed'))`,
	`ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS roster_frozen BOOLEAN NOT NULL DEFAULT FALSE`,
	`ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS ordinary_host TEXT NOT NULL DEFAULT '', ADD COLUMN IF NOT EXISTS ordinary_address_group_id BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS ordinary_entry_revision BIGINT NOT NULL DEFAULT 1`,
	`CREATE OR REPLACE FUNCTION bump_investigation_ordinary_entry_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.ordinary_entry_revision := OLD.ordinary_entry_revision + 1;
    RETURN NEW;
END
$$`,
	`DO $$ BEGIN
IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_group'::regclass AND tgname='investigation_ordinary_entry_revision') THEN
    CREATE TRIGGER investigation_ordinary_entry_revision
    BEFORE UPDATE OF ordinary_host, ordinary_address_group_id ON v2_dispatch_investigation_group
    FOR EACH ROW WHEN (ROW(OLD.ordinary_host, OLD.ordinary_address_group_id) IS DISTINCT FROM ROW(NEW.ordinary_host, NEW.ordinary_address_group_id))
    EXECUTE FUNCTION bump_investigation_ordinary_entry_revision();
END IF;
END $$`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_investigation_ordinary_delivery(
group_id BIGINT NOT NULL,
generation BIGINT NOT NULL,
entry_revision BIGINT NOT NULL,
user_id BIGINT NOT NULL,
delivered_at BIGINT NOT NULL,
PRIMARY KEY(group_id,generation,entry_revision,user_id))`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_global_member(user_id BIGINT PRIMARY KEY,group_id BIGINT NOT NULL REFERENCES v2_dispatch_investigation_group(id),joined_at BIGINT NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS idx_dispatch_global_group ON v2_dispatch_global_member(group_id,user_id)`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_host_exposure(host TEXT NOT NULL,user_id BIGINT NOT NULL,first_at BIGINT NOT NULL,last_at BIGINT NOT NULL,PRIMARY KEY(host,user_id))`,
	`CREATE TABLE IF NOT EXISTS v2_dispatch_whitelist_fault(root_id BIGINT NOT NULL,group_id BIGINT NOT NULL,generation BIGINT NOT NULL,first_failure_at BIGINT NOT NULL,confirmed_at BIGINT NOT NULL,PRIMARY KEY(group_id,generation,first_failure_at))`,
	`CREATE INDEX IF NOT EXISTS idx_dispatch_whitelist_fault_family ON v2_dispatch_whitelist_fault(root_id,confirmed_at)`,
	`DO $$ BEGIN IF EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='v2_dispatch_investigation_group'::regclass AND conname='v2_dispatch_investigation_group_lifecycle_role_check' AND pg_get_constraintdef(oid) NOT LIKE '%stable%') THEN ALTER TABLE v2_dispatch_investigation_group DROP CONSTRAINT v2_dispatch_investigation_group_lifecycle_role_check; ALTER TABLE v2_dispatch_investigation_group ADD CONSTRAINT v2_dispatch_investigation_group_lifecycle_role_check CHECK(lifecycle_role IN('ordinary','stable','whitelist','review')); END IF; END $$`,
	// Keep receipt identity independent of a group's display name or generation.
	// An origin is the existing business selector, never an all-node override.
	`CREATE TABLE IF NOT EXISTS v2_dispatch_stability_receipt(origin_host TEXT NOT NULL,user_id BIGINT NOT NULL,host TEXT NOT NULL,first_at BIGINT NOT NULL,last_at BIGINT NOT NULL,PRIMARY KEY(origin_host,user_id))`,
	`CREATE INDEX IF NOT EXISTS idx_dispatch_stability_host ON v2_dispatch_stability_receipt(host,user_id)`,
	// Import each existing round once. Resets must not resurrect evidence from
	// before a confirmed fault, host edit, or manual confirmation.
	`ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS normal_history_imported BOOLEAN NOT NULL DEFAULT FALSE`,
	`ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS observation_repair_pending BOOLEAN NOT NULL DEFAULT FALSE`,
	// Repair only untouched system-created singleton non-recipients. The birth
	// audit is authoritative; never infer innocence from a current missing log,
	// rewrite past audits, or override a later administrator's decision.
	`DO $$ BEGIN
IF to_regclass('v2_entry_routing') IS NOT NULL THEN
 IF EXISTS (SELECT FROM v2_entry_routing WHERE id=1 AND enabled) THEN RETURN; END IF;
END IF;
IF to_regclass('v2_dispatch_monitor') IS NOT NULL THEN WITH corrected AS (
UPDATE v2_dispatch_investigation_group g SET kind='observation',name='观察',manual_only=FALSE,
observation_repair_pending=TRUE,revision=revision+1,reason='历史未拉取单人组分类已纠正，等待分配健康观察入口'
WHERE g.active AND g.kind='confirmed' AND g.name='实锤内鬼' AND g.manual_only AND g.revision=1 AND g.generation=1
AND g.route_scope='business' AND g.lifecycle_role='ordinary' AND g.policy='smart'
AND NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_event x WHERE x.group_id=g.id AND x.kind IN('edited','confirmed_entry','members_moved','members_admitted'))
AND EXISTS(SELECT 1 FROM v2_dispatch_monitor m WHERE m.id=g.monitor_id AND NOT COALESCE((to_jsonb(m)->>'deleted')::boolean,FALSE))
AND EXISTS(SELECT 1 FROM v2_dispatch_investigation_event e CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(e.payload->'partitions')='array' THEN e.payload->'partitions' ELSE '[]'::jsonb END) p
WHERE e.group_id=g.parent_id AND e.root_id=g.root_id AND e.kind='filtered' AND e.created_at BETWEEN g.created_at-1 AND g.created_at+1
AND p->>'group_id'=g.id::text AND p->>'host'=g.host AND p->>'kind'='confirmed'
AND jsonb_array_length(CASE WHEN jsonb_typeof(p->'user_ids')='array' THEN p->'user_ids' ELSE '[]'::jsonb END)=1
AND e.payload->'before'->>'host'=g.host
AND COALESCE(e.payload->'unpulled_ids','[]'::jsonb) @> (p->'user_ids')
AND NOT (COALESCE(e.payload->'pulled_ids','[]'::jsonb) @> (p->'user_ids'))
AND EXISTS(SELECT 1 FROM v2_dispatch_investigation_member a JOIN v2_user u ON u.id=a.user_id WHERE a.group_id=g.id AND a.user_id::text=p->'user_ids'->>0)
AND NOT EXISTS(SELECT 1 FROM v2_dispatch_investigation_member a WHERE a.group_id=g.id AND a.user_id::text<>p->'user_ids'->>0))
RETURNING g.id,g.root_id,g.parent_id,g.host)
INSERT INTO v2_dispatch_investigation_event(root_id,group_id,kind,created_at,payload)
SELECT root_id,id,'observation_corrected',EXTRACT(EPOCH FROM clock_timestamp())::bigint,
jsonb_build_object('host',host,'parent_group_id',parent_id,'reason','原筛选未拉取分支被单人规则误标，恢复观察并补发健康入口') FROM corrected; END IF; END $$`,
}, dispatchConfirmationSchema...)
