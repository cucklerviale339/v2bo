-- One bounded sample per local account. An empty UA is a known client;
-- NULL represents a successful response with no usable, safe UA sample.
CREATE TABLE IF NOT EXISTS v2_entry_client_sample (
 user_id bigint PRIMARY KEY CHECK (user_id > 0),
 epoch bigint NOT NULL CHECK (epoch > 0),
 delivered_at bigint NOT NULL,
 completed_ns bigint NOT NULL,
 receipt_id bigint NOT NULL,
 channel text NOT NULL CHECK (channel IN ('subscription','app','provider','nodes')),
 user_agent text CHECK (octet_length(user_agent) <= 512)
);
CREATE INDEX IF NOT EXISTS entry_client_sample_retention ON v2_entry_client_sample(delivered_at);

-- Some bootstrap and schema-only fixtures create the user table later.
-- Install referential cleanup as soon as its unique account key exists.
DO $$
BEGIN
 IF EXISTS (
  SELECT 1 FROM pg_index i JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=i.indkey[0]
   WHERE i.indrelid=to_regclass('v2_user') AND a.attname='id' AND i.indisunique
    AND i.indisvalid AND i.indimmediate AND i.indnkeyatts=1 AND i.indpred IS NULL
 ) AND NOT EXISTS (
  SELECT 1 FROM pg_constraint WHERE conrelid='v2_entry_client_sample'::regclass AND conname='entry_client_sample_user'
 ) THEN
  ALTER TABLE v2_entry_client_sample ADD CONSTRAINT entry_client_sample_user
   FOREIGN KEY (user_id) REFERENCES v2_user(id) ON DELETE CASCADE;
 END IF;
END $$;
