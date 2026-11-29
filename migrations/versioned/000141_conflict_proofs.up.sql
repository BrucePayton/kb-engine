ALTER TABLE conflict_cases ADD COLUMN details TEXT NOT NULL DEFAULT '{}';
ALTER TABLE conflict_cases ADD COLUMN group_id VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE conflict_cases ADD COLUMN doc_a VARCHAR(36) NOT NULL DEFAULT '';
ALTER TABLE conflict_cases ADD COLUMN doc_b VARCHAR(36) NOT NULL DEFAULT '';
ALTER TABLE conflict_scans ADD COLUMN diagnostics TEXT NOT NULL DEFAULT '{}';
ALTER TABLE conflict_decisions ADD COLUMN suggestion_id VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE conflict_cases ADD COLUMN topic TEXT NOT NULL DEFAULT '';
CREATE INDEX conflict_topics ON conflict_cases(kb_id, topic);
CREATE INDEX conflict_groups ON conflict_cases(kb_id, group_id);
CREATE INDEX conflict_doc_a ON conflict_cases(kb_id, doc_a);
CREATE INDEX conflict_doc_b ON conflict_cases(kb_id, doc_b);
UPDATE conflict_scopes SET generation=generation+1;
CREATE FUNCTION conflict_context_insert_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
  UPDATE conflict_cases SET status='stale', revision=revision+1 WHERE kb_id=NEW.knowledge_base_id AND status<>'stale' AND (doc_a=NEW.knowledge_id OR doc_b=NEW.knowledge_id);
  RETURN NULL;
END; $$;
CREATE TRIGGER conflict_context_insert AFTER INSERT ON chunks FOR EACH ROW EXECUTE FUNCTION conflict_context_insert_fn();
CREATE FUNCTION conflict_context_update_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
  UPDATE conflict_cases SET status='stale', revision=revision+1 WHERE kb_id=OLD.knowledge_base_id AND status<>'stale' AND (doc_a=OLD.knowledge_id OR doc_b=OLD.knowledge_id);
  UPDATE conflict_cases SET status='stale', revision=revision+1 WHERE kb_id=NEW.knowledge_base_id AND status<>'stale' AND (doc_a=NEW.knowledge_id OR doc_b=NEW.knowledge_id);
  RETURN NULL;
END; $$;
CREATE TRIGGER conflict_context_update AFTER UPDATE OF content, metadata, is_enabled, start_at, end_at, chunk_type, knowledge_id, deleted_at, knowledge_base_id ON chunks FOR EACH ROW WHEN (OLD.content IS DISTINCT FROM NEW.content OR OLD.metadata IS DISTINCT FROM NEW.metadata OR OLD.is_enabled IS DISTINCT FROM NEW.is_enabled OR OLD.start_at IS DISTINCT FROM NEW.start_at OR OLD.end_at IS DISTINCT FROM NEW.end_at OR OLD.chunk_type IS DISTINCT FROM NEW.chunk_type OR OLD.knowledge_id IS DISTINCT FROM NEW.knowledge_id OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at OR OLD.knowledge_base_id IS DISTINCT FROM NEW.knowledge_base_id) EXECUTE FUNCTION conflict_context_update_fn();
CREATE FUNCTION conflict_context_delete_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
  UPDATE conflict_cases SET status='stale', revision=revision+1 WHERE kb_id=OLD.knowledge_base_id AND status<>'stale' AND (doc_a=OLD.knowledge_id OR doc_b=OLD.knowledge_id);
  RETURN NULL;
END; $$;
CREATE TRIGGER conflict_context_delete AFTER DELETE ON chunks FOR EACH ROW EXECUTE FUNCTION conflict_context_delete_fn();
