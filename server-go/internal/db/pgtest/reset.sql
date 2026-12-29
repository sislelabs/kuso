CREATE SCHEMA pgtest;

-- The template's rows and sequences.
DO $$
DECLARE
	t record;
	n bigint := 0;
	filled boolean;
BEGIN
	CREATE TABLE pgtest.seed (tbl text PRIMARY KEY, copy text, cols text);
	FOR t IN SELECT c.oid, c.relname FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition LOOP
		EXECUTE format('SELECT EXISTS (SELECT 1 FROM public.%I)', t.relname) INTO filled;
		CONTINUE WHEN NOT filled;
		n := n + 1;
		EXECUTE format('CREATE TABLE pgtest.%I AS SELECT * FROM public.%I', 'seed' || n, t.relname);
		INSERT INTO pgtest.seed SELECT t.relname, 'seed' || n, string_agg(quote_ident(attname), ', ' ORDER BY attnum)
			FROM pg_attribute WHERE attrelid = t.oid AND attnum > 0 AND NOT attisdropped AND attgenerated = '';
	END LOOP;
	CREATE TABLE pgtest.seq AS SELECT sequencename AS name, start_value, last_value FROM pg_sequences WHERE schemaname = 'public';
END $$;

-- shape changes when a table, column, index, constraint, trigger, function
-- or per-database setting does.
CREATE FUNCTION pgtest.shape() RETURNS text LANGUAGE sql AS $$
	SELECT md5(concat_ws('|',
		(SELECT string_agg(concat(oid, relkind, relnatts, relispartition), ',' ORDER BY oid) FROM pg_class WHERE relnamespace = 'public'::regnamespace),
		(SELECT string_agg(concat(a.attrelid, a.attname, a.atttypid, a.attnotnull, a.atthasdef), ',' ORDER BY a.attrelid, a.attnum) FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
			WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND a.attnum > 0),
		(SELECT string_agg(concat(conrelid, conname, convalidated, confdeltype), ',' ORDER BY oid) FROM pg_constraint WHERE connamespace = 'public'::regnamespace),
		(SELECT string_agg(concat(indexrelid, indisvalid), ',' ORDER BY indexrelid) FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid WHERE c.relnamespace = 'public'::regnamespace),
		(SELECT string_agg(concat(tgrelid, tgname, tgenabled), ',' ORDER BY oid) FROM pg_trigger WHERE NOT tgisinternal),
		(SELECT string_agg(concat(oid, md5(prosrc)), ',' ORDER BY oid) FROM pg_proc WHERE pronamespace = 'public'::regnamespace),
		(SELECT string_agg(nspname, ',' ORDER BY nspname) FROM pg_namespace WHERE nspname NOT LIKE 'pg_%'),
		(SELECT string_agg(array_to_string(setconfig, ','), ',' ORDER BY setrole) FROM pg_db_role_setting WHERE setdatabase = (SELECT oid FROM pg_database WHERE datname = current_database()))
	))
$$;

CREATE FUNCTION pgtest.reset() RETURNS text LANGUAGE plpgsql
	SET session_replication_role = replica SET lock_timeout = '2s' SET statement_timeout = '30s' AS $$
DECLARE
	t record;
	filled boolean;
BEGIN
	FOR t IN SELECT c.oid, c.relname, c.relkind, s.copy, s.cols FROM pg_class c LEFT JOIN pgtest.seed s ON s.tbl = c.relname
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition LOOP
		IF t.copy IS NULL THEN
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM public.%I)', t.relname) INTO filled;
			CONTINUE WHEN NOT filled AND pg_relation_size(t.oid) < 1000000;
		END IF;
		IF t.relkind = 'r' AND pg_relation_size(t.oid) < 1000000 THEN
			EXECUTE format('DELETE FROM public.%I', t.relname);
		ELSE
			-- CASCADE only names the tables; they are emptied by this loop too.
			EXECUTE format('TRUNCATE public.%I CASCADE', t.relname);
		END IF;
	END LOOP;
	FOR t IN SELECT * FROM pgtest.seed LOOP
		EXECUTE format('INSERT INTO public.%I (%s) OVERRIDING SYSTEM VALUE SELECT %s FROM pgtest.%I', t.tbl, t.cols, t.cols, t.copy);
	END LOOP;
	PERFORM setval(format('public.%I', q.name)::regclass, coalesce(q.last_value, q.start_value), q.last_value IS NOT NULL) FROM pgtest.seq q
		JOIN pg_class c ON c.relname = q.name AND c.relkind = 'S' AND c.relnamespace = 'public'::regnamespace;
	RETURN pgtest.shape();
END $$;
