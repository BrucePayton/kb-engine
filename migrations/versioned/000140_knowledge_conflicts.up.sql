CREATE TABLE conflict_scopes (
    kb_id VARCHAR(36) PRIMARY KEY REFERENCES knowledge_bases(id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL, enabled BOOLEAN NOT NULL DEFAULT false,
    generation BIGINT NOT NULL DEFAULT 1, scanned BIGINT NOT NULL DEFAULT 0,
    active VARCHAR(36) NOT NULL DEFAULT '',
    last_run VARCHAR(36) NOT NULL DEFAULT '', baseline TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE conflict_scans (
    id VARCHAR(36) PRIMARY KEY, kb_id VARCHAR(36) NOT NULL REFERENCES conflict_scopes(kb_id) ON DELETE CASCADE,
    generation BIGINT NOT NULL, status TEXT NOT NULL, processed INTEGER NOT NULL DEFAULT 0,
    total INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL
);
CREATE INDEX conflict_scans_scope ON conflict_scans(kb_id, created_at);
CREATE TABLE conflict_cache (
    kb_id VARCHAR(36) NOT NULL REFERENCES conflict_scopes(kb_id) ON DELETE CASCADE,
    cache_key VARCHAR(64) NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(kb_id, cache_key)
);
CREATE TABLE conflict_cases (
    id VARCHAR(64) PRIMARY KEY, kb_id VARCHAR(36) NOT NULL REFERENCES conflict_scopes(kb_id) ON DELETE CASCADE,
    key_a VARCHAR(64) NOT NULL, key_b VARCHAR(64) NOT NULL,
    source_a VARCHAR(36) NOT NULL, source_b VARCHAR(36) NOT NULL, side_a TEXT NOT NULL, side_b TEXT NOT NULL,
    reason TEXT NOT NULL, status VARCHAR(20) NOT NULL, revision BIGINT NOT NULL, scan_id VARCHAR(36) NOT NULL
);
CREATE INDEX conflict_cases_scope ON conflict_cases(kb_id, status);
CREATE INDEX conflict_cases_a ON conflict_cases(kb_id, source_a);
CREATE INDEX conflict_cases_b ON conflict_cases(kb_id, source_b);
CREATE TABLE conflict_decisions (
    case_id VARCHAR(64) NOT NULL REFERENCES conflict_cases(id) ON DELETE CASCADE, revision BIGINT NOT NULL,
    actor TEXT NOT NULL, action TEXT NOT NULL, created_at TIMESTAMP NOT NULL, PRIMARY KEY(case_id, revision)
);
CREATE FUNCTION conflict_chunks_insert_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = NEW.knowledge_base_id;
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_chunks_insert AFTER INSERT ON chunks FOR EACH ROW EXECUTE FUNCTION conflict_chunks_insert_fn();
CREATE FUNCTION conflict_chunks_update_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = NEW.knowledge_base_id;
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = OLD.knowledge_base_id AND OLD.knowledge_base_id <> NEW.knowledge_base_id;
    UPDATE conflict_cases SET status = 'stale', revision = revision + 1 WHERE kb_id = OLD.knowledge_base_id AND status <> 'stale' AND (source_a = OLD.id OR source_b = OLD.id);
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_chunks_update AFTER UPDATE OF content, metadata, is_enabled, start_at, end_at, chunk_type, knowledge_id, deleted_at, knowledge_base_id ON chunks FOR EACH ROW WHEN (OLD.content IS DISTINCT FROM NEW.content OR OLD.metadata IS DISTINCT FROM NEW.metadata OR OLD.is_enabled IS DISTINCT FROM NEW.is_enabled OR OLD.start_at IS DISTINCT FROM NEW.start_at OR OLD.end_at IS DISTINCT FROM NEW.end_at OR OLD.chunk_type IS DISTINCT FROM NEW.chunk_type OR OLD.knowledge_id IS DISTINCT FROM NEW.knowledge_id OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at OR OLD.knowledge_base_id IS DISTINCT FROM NEW.knowledge_base_id) EXECUTE FUNCTION conflict_chunks_update_fn();
CREATE FUNCTION conflict_chunks_delete_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = OLD.knowledge_base_id;
    UPDATE conflict_cases SET status = 'stale', revision = revision + 1 WHERE kb_id = OLD.knowledge_base_id AND status <> 'stale' AND (source_a = OLD.id OR source_b = OLD.id);
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_chunks_delete AFTER DELETE ON chunks FOR EACH ROW EXECUTE FUNCTION conflict_chunks_delete_fn();
CREATE FUNCTION conflict_wiki_pages_insert_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = NEW.knowledge_base_id;
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_wiki_pages_insert AFTER INSERT ON wiki_pages FOR EACH ROW EXECUTE FUNCTION conflict_wiki_pages_insert_fn();
CREATE FUNCTION conflict_wiki_pages_update_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = NEW.knowledge_base_id;
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = OLD.knowledge_base_id AND OLD.knowledge_base_id <> NEW.knowledge_base_id;
    UPDATE conflict_cases SET status = 'stale', revision = revision + 1 WHERE kb_id = OLD.knowledge_base_id AND status <> 'stale' AND (source_a = OLD.id OR source_b = OLD.id);
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_wiki_pages_update AFTER UPDATE OF content, title, status, source_refs, chunk_refs, deleted_at, knowledge_base_id ON wiki_pages FOR EACH ROW WHEN (OLD.content IS DISTINCT FROM NEW.content OR OLD.title IS DISTINCT FROM NEW.title OR OLD.status IS DISTINCT FROM NEW.status OR OLD.source_refs IS DISTINCT FROM NEW.source_refs OR OLD.chunk_refs IS DISTINCT FROM NEW.chunk_refs OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at OR OLD.knowledge_base_id IS DISTINCT FROM NEW.knowledge_base_id) EXECUTE FUNCTION conflict_wiki_pages_update_fn();
CREATE FUNCTION conflict_wiki_pages_delete_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = OLD.knowledge_base_id;
    UPDATE conflict_cases SET status = 'stale', revision = revision + 1 WHERE kb_id = OLD.knowledge_base_id AND status <> 'stale' AND (source_a = OLD.id OR source_b = OLD.id);
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_wiki_pages_delete AFTER DELETE ON wiki_pages FOR EACH ROW EXECUTE FUNCTION conflict_wiki_pages_delete_fn();
CREATE FUNCTION conflict_knowledges_insert_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = NEW.knowledge_base_id;
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_knowledges_insert AFTER INSERT ON knowledges FOR EACH ROW EXECUTE FUNCTION conflict_knowledges_insert_fn();
CREATE FUNCTION conflict_knowledges_update_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = NEW.knowledge_base_id;
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = OLD.knowledge_base_id AND OLD.knowledge_base_id <> NEW.knowledge_base_id;
    UPDATE conflict_cases SET status = 'stale', revision = revision + 1 WHERE kb_id = OLD.knowledge_base_id AND status <> 'stale' AND (source_a IN (SELECT id FROM chunks WHERE knowledge_id = OLD.id) OR source_b IN (SELECT id FROM chunks WHERE knowledge_id = OLD.id));
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_knowledges_update AFTER UPDATE OF title, enable_status, parse_status, deleted_at, knowledge_base_id ON knowledges FOR EACH ROW WHEN (OLD.title IS DISTINCT FROM NEW.title OR OLD.enable_status IS DISTINCT FROM NEW.enable_status OR OLD.parse_status IS DISTINCT FROM NEW.parse_status OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at OR OLD.knowledge_base_id IS DISTINCT FROM NEW.knowledge_base_id) EXECUTE FUNCTION conflict_knowledges_update_fn();
CREATE FUNCTION conflict_knowledges_delete_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = OLD.knowledge_base_id;
    UPDATE conflict_cases SET status = 'stale', revision = revision + 1 WHERE kb_id = OLD.knowledge_base_id AND status <> 'stale' AND (source_a IN (SELECT id FROM chunks WHERE knowledge_id = OLD.id) OR source_b IN (SELECT id FROM chunks WHERE knowledge_id = OLD.id));
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_knowledges_delete AFTER DELETE ON knowledges FOR EACH ROW EXECUTE FUNCTION conflict_knowledges_delete_fn();
CREATE FUNCTION conflict_kb_change_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    DELETE FROM conflict_scopes WHERE kb_id = NEW.id AND NEW.deleted_at IS NOT NULL;
    UPDATE conflict_scopes SET generation = generation + 1 WHERE kb_id = NEW.id AND NEW.deleted_at IS NULL;
    RETURN NULL;
END; $$;
CREATE TRIGGER conflict_kb_change AFTER UPDATE OF deleted_at, summary_model_id, indexing_strategy ON knowledge_bases FOR EACH ROW WHEN (OLD.deleted_at IS DISTINCT FROM NEW.deleted_at OR OLD.summary_model_id IS DISTINCT FROM NEW.summary_model_id OR OLD.indexing_strategy IS DISTINCT FROM NEW.indexing_strategy) EXECUTE FUNCTION conflict_kb_change_fn();
