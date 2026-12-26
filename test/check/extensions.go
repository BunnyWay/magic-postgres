package check

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// question asks an extension something with a known answer.
type question struct {
	// prepare installs the extension, and adds data and an index.
	prepare string
	// ask returns one text. It runs without table scans, so that the answer
	// comes from the index.
	ask    string
	answer string
}

// questions has one entry for each extension in the image. An extension in the
// image without an entry fails a test. An installed extension without an entry
// is a problem.
//
// Some extensions look at the server itself. Their answer is only "true",
// because the numbers change.
var questions = map[string]question{
	// The index check of this package uses amcheck too.
	"amcheck": {
		prepare: `create extension if not exists amcheck;
			create table check_amcheck (n int primary key);
			insert into check_amcheck select generate_series(1, 1000)`,
		ask:    `select bt_index_check('check_amcheck_pkey', true)::text || 'no damage'`,
		answer: "no damage",
	},
	"autoinc": {
		prepare: `create extension if not exists autoinc;
			create sequence check_autoinc_next start 10;
			create table check_autoinc (n int);
			create trigger next before insert on check_autoinc for each row execute function autoinc(n, check_autoinc_next);
			insert into check_autoinc values (null), (null)`,
		ask:    `select string_agg(n::text, ',' order by n) from check_autoinc`,
		answer: "10,11",
	},
	"bloom": {
		prepare: `create extension if not exists bloom;
			create table check_bloom as select n as a, n * 2 as b from generate_series(1, 1000) n;
			create index on check_bloom using bloom (a, b)`,
		ask:    `select string_agg(a::text, ',') from check_bloom where b = 1000`,
		answer: "500",
	},
	"btree_gin": {
		prepare: `create extension if not exists btree_gin;
			create table check_btree_gin as select n from generate_series(1, 1000) n;
			create index on check_btree_gin using gin (n)`,
		ask:    `select string_agg(n::text, ',') from check_btree_gin where n = 500`,
		answer: "500",
	},
	"btree_gist": {
		prepare: `create extension if not exists btree_gist;
			create table check_btree_gist as select n from generate_series(1, 1000) n;
			create index on check_btree_gist using gist (n)`,
		ask:    `select n::text from check_btree_gist order by n <-> 500 limit 1`,
		answer: "500",
	},
	"citext": {
		prepare: `create extension if not exists citext;
			create table check_citext (name citext primary key);
			insert into check_citext select 'Name ' || n from generate_series(1, 1000) n`,
		ask:    `select string_agg(name::text, ',') from check_citext where name = 'nAME 500'`,
		answer: "Name 500",
	},
	"cube": {
		prepare: `create extension if not exists cube;
			create table check_cube as select cube(array[n, n]::float8[]) as c from generate_series(1, 1000) n;
			create index on check_cube using gist (c)`,
		ask:    `select string_agg(c::text, ',') from check_cube where c <@ '(499.5, 499.5), (500.5, 500.5)'`,
		answer: "(500, 500)",
	},
	"dblink": {
		prepare: `create extension if not exists dblink`,
		ask: `select answer from dblink(format('host=/run/postgresql user=%L dbname=%L', current_user, current_database()),
			'select 42') as t (answer text)`,
		answer: "42",
	},
	"dict_int": {
		prepare: `create extension if not exists dict_int`,
		ask:     `select ts_lexize('intdict', '12345678')::text`,
		answer:  "{123456}",
	},
	"dict_xsyn": {
		prepare: `create extension if not exists dict_xsyn;
			alter text search dictionary xsyn (rules = 'xsyn_sample', keeporig = true, matchorig = true, keepsynonyms = true, matchsynonyms = false)`,
		ask:    `select ts_lexize('xsyn', 'supernova')::text`,
		answer: "{supernova,sn,sne,1987a}",
	},
	"earthdistance": {
		prepare: `create extension if not exists earthdistance cascade;
			create table check_earth as select n, ll_to_earth(n / 100.0, 14.5) as place from generate_series(1, 1000) n;
			create index on check_earth using gist (place)`,
		ask: `select string_agg(n::text, ',' order by n) from check_earth
			where earth_box(ll_to_earth(5, 14.5), 1200) @> place and earth_distance(ll_to_earth(5, 14.5), place) < 1200`,
		answer: "499,500,501",
	},
	"file_fdw": {
		prepare: `create extension if not exists file_fdw;
			create server check_file foreign data wrapper file_fdw;
			create foreign table check_file_fdw (answer text) server check_file options (program 'echo 42')`,
		ask:    `select answer from check_file_fdw`,
		answer: "42",
	},
	"fuzzystrmatch": {
		prepare: `create extension if not exists fuzzystrmatch`,
		ask:     `select levenshtein('kitten', 'sitting') || soundex('Robert')`,
		answer:  "3R163",
	},
	"hstore": {
		prepare: `create extension if not exists hstore;
			create table check_hstore as select n, hstore('key', n::text) as h from generate_series(1, 1000) n;
			create index on check_hstore using gin (h)`,
		ask:    `select string_agg(n::text, ',') from check_hstore where h @> 'key=>500'`,
		answer: "500",
	},
	"insert_username": {
		prepare: `create extension if not exists insert_username;
			create table check_insert_username (name text);
			create trigger name before insert on check_insert_username for each row execute function insert_username(name);
			insert into check_insert_username values ('somebody')`,
		ask:    `select (count(*) = 1 and min(name) <> 'somebody')::text from check_insert_username`,
		answer: "true",
	},
	"intagg": {
		prepare: `create extension if not exists intagg`,
		ask:     `select int_array_aggregate(n)::text from generate_series(1, 3) n`,
		answer:  "{1,2,3}",
	},
	"intarray": {
		prepare: `create extension if not exists intarray;
			create table check_intarray as select array[n, n + 1] as list from generate_series(1, 1000) n;
			create index on check_intarray using gist (list gist__int_ops)`,
		ask:    `select string_agg(list::text, ',' order by list) from check_intarray where list @@ '500'`,
		answer: "{499,500},{500,501}",
	},
	"isn": {
		prepare: `create extension if not exists isn;
			create table check_isn (number isbn primary key);
			insert into check_isn values ('0-393-04002-X')`,
		ask:    `select isbn13(number)::text from check_isn where number = '978-0-393-04002-9'`,
		answer: "978-0-393-04002-9",
	},
	"lo": {
		prepare: `create extension if not exists lo;
			create table check_lo (object lo);
			create trigger clean before update or delete on check_lo for each row execute function lo_manage(object);
			insert into check_lo values (lo_from_bytea(0, 'old')), (lo_from_bytea(0, 'object'));
			delete from check_lo where convert_from(lo_get(object::oid), 'UTF8') = 'old'`,
		ask:    `select string_agg(convert_from(lo_get(object::oid), 'UTF8'), ',') from check_lo`,
		answer: "object",
	},
	"ltree": {
		prepare: `create extension if not exists ltree;
			create table check_ltree as select ('top.n' || n || '.end')::ltree as path from generate_series(1, 1000) n;
			create index on check_ltree using gist (path)`,
		ask:    `select string_agg(path::text, ',') from check_ltree where path <@ 'top.n500'`,
		answer: "top.n500.end",
	},
	"moddatetime": {
		prepare: `create extension if not exists moddatetime;
			create table check_moddatetime (n int, changed timestamptz);
			create trigger changed before update on check_moddatetime for each row execute function moddatetime(changed);
			insert into check_moddatetime values (1, '2000-01-01');
			update check_moddatetime set n = 2`,
		ask:    `select (changed > '2020-01-01')::text from check_moddatetime`,
		answer: "true",
	},
	"pageinspect": {
		prepare: `create extension if not exists pageinspect;
			create table check_pageinspect as select 1 as n`,
		ask:    `select pagesize::text from page_header(get_raw_page('check_pageinspect', 0))`,
		answer: "8192",
	},
	"pg_buffercache": {
		prepare: `create extension if not exists pg_buffercache`,
		ask:     `select (count(*) > 0)::text from pg_buffercache`,
		answer:  "true",
	},
	"pg_cron": {
		prepare: `create extension if not exists pg_cron;
			select cron.schedule('check', '0 0 1 1 *', 'select 1')`,
		ask:    `select schedule from cron.job where jobname = 'check' and active`,
		answer: "0 0 1 1 *",
	},
	"pg_freespacemap": {
		prepare: `create extension if not exists pg_freespacemap;
			create table check_pg_freespacemap as select 1 as n`,
		ask:    `select (pg_freespace('check_pg_freespacemap', 0) >= 0)::text`,
		answer: "true",
	},
	// It reads snapshots of logical replication. There is none here, so it
	// must report that the file does not exist.
	"pg_logicalinspect": {
		prepare: `create extension if not exists pg_logicalinspect;
			create function check_pg_logicalinspect() returns text language plpgsql as $$
			begin
				perform pg_get_logical_snapshot_meta('0-40796E18.snap');
				return 'a snapshot';
			exception when undefined_file then return 'no snapshot';
			end $$`,
		ask:    `select check_pg_logicalinspect()`,
		answer: "no snapshot",
	},
	"pg_prewarm": {
		prepare: `create extension if not exists pg_prewarm;
			create table check_pg_prewarm as select 1 as n`,
		ask:    `select pg_prewarm('check_pg_prewarm')::text`,
		answer: "1",
	},
	"pg_stash_advice": {
		prepare: `create extension if not exists pg_stash_advice`,
		ask:     `select (count(*) >= 0)::text from pg_get_advice_stashes()`,
		answer:  "true",
	},
	"pg_stat_statements": {
		prepare: `create extension if not exists pg_stat_statements`,
		ask:     `select (count(*) > 0)::text from pg_stat_statements`,
		answer:  "true",
	},
	"pg_surgery": {
		prepare: `create extension if not exists pg_surgery;
			create table check_pg_surgery as select 42 as n;
			select heap_force_freeze('check_pg_surgery', array['(0,1)']::tid[])`,
		ask:    `select string_agg(n::text, ',') from check_pg_surgery`,
		answer: "42",
	},
	"pg_trgm": {
		prepare: `create extension if not exists pg_trgm;
			create table check_pg_trgm as select 'word ' || n as w from generate_series(1, 1000) n;
			create index on check_pg_trgm using gin (w gin_trgm_ops)`,
		ask:    `select string_agg(w, ',' order by w) from check_pg_trgm where w like '%rd 99%'`,
		answer: "word 99,word 990,word 991,word 992,word 993,word 994,word 995,word 996,word 997,word 998,word 999",
	},
	"pg_visibility": {
		prepare: `create extension if not exists pg_visibility;
			create table check_pg_visibility as select 1 as n`,
		ask:    `select count(*)::text from pg_check_visible('check_pg_visibility')`,
		answer: "0",
	},
	"pg_walinspect": {
		prepare: `create extension if not exists pg_walinspect`,
		ask:     `select (end_lsn > start_lsn)::text from pg_get_wal_record_info((select redo_lsn from pg_control_checkpoint()))`,
		answer:  "true",
	},
	"pgcrypto": {
		prepare: `create extension if not exists pgcrypto`,
		ask:     `select pgp_sym_decrypt(pgp_sym_encrypt('text', 'key'), 'key') || encode(digest('abc', 'sha256'), 'hex')`,
		answer:  "textba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
	},
	"pgrowlocks": {
		prepare: `create extension if not exists pgrowlocks;
			create table check_pgrowlocks as select 1 as n`,
		ask:    `select count(*)::text from pgrowlocks('check_pgrowlocks')`,
		answer: "0",
	},
	"pgstattuple": {
		prepare: `create extension if not exists pgstattuple;
			create table check_pgstattuple as select generate_series(1, 100) as n`,
		ask:    `select tuple_count::text from pgstattuple('check_pgstattuple')`,
		answer: "100",
	},
	"plpgsql": {
		prepare: `create function check_plpgsql(n int) returns int language plpgsql as 'begin return n * 2; end'`,
		ask:     `select check_plpgsql(21)::text`,
		answer:  "42",
	},
	// The first answer comes from the index. The second one needs the table of
	// coordinate systems and the files of the library PROJ.
	"postgis": {
		prepare: `create extension if not exists postgis;
			create table check_postgis as select n, st_setsrid(st_makepoint(n / 100.0, 50), 4326) as place from generate_series(1, 1000) n;
			create index on check_postgis using gist (place)`,
		ask: `select string_agg(n::text, ',' order by n) || ' ' ||
				st_astext(st_transform('srid=4326;point(9 0)'::geometry, 32632), 0)
			from check_postgis where place && st_makeenvelope(4.985, 49, 5.015, 51, 4326)`,
		answer: "499,500,501 POINT(500000 0)",
	},
	"postgis_raster": {
		prepare: `create extension if not exists postgis_raster cascade;
			create table check_postgis_raster as
				select st_addband(st_makeemptyraster(10, 10, 0, 0, 1), '8BUI'::text, 42) as picture;
			create index on check_postgis_raster using gist (st_convexhull(picture))`,
		ask:    `select st_value(picture, 5, 5)::text from check_postgis_raster where st_convexhull(picture) && st_makepoint(1, -1)`,
		answer: "42",
	},
	"postgis_sfcgal": {
		prepare: `create extension if not exists postgis_sfcgal cascade`,
		ask:     `select round(cg_3darea('polygon z ((0 0 0, 0 4 0, 4 4 0, 4 0 0, 0 0 0))'::geometry))::text`,
		answer:  "16",
	},
	"postgis_topology": {
		prepare: `create extension if not exists postgis_topology cascade;
			select topology.createtopology('check_topology', 4326);
			select topology.st_addisonode('check_topology', null, 'srid=4326;point(1 2)'::geometry)`,
		ask:    `select string_agg(st_astext(geom), ',') from check_topology.node`,
		answer: "POINT(1 2)",
	},
	"postgres_fdw": {
		prepare: `create extension if not exists postgres_fdw;
			create table check_postgres_fdw as select 42 as n;
			do $$ begin
				execute format('create server check_postgres foreign data wrapper postgres_fdw options (host ''/run/postgresql'', dbname %L)', current_database());
				execute format('create user mapping for current_user server check_postgres options (user %L)', current_user);
			end $$;
			create foreign table check_postgres_fdw_remote (n int) server check_postgres options (table_name 'check_postgres_fdw')`,
		ask:    `select n::text from check_postgres_fdw_remote`,
		answer: "42",
	},
	"refint": {
		prepare: `create extension if not exists refint;
			create table check_refint_parent (n int primary key);
			create table check_refint (n int);
			create trigger parent after insert on check_refint for each row
				execute function check_primary_key('n', 'check_refint_parent', 'n');
			insert into check_refint_parent values (1);
			insert into check_refint values (1);
			do $$ begin
				insert into check_refint values (2);
			exception when others then null;
			end $$`,
		ask:    `select string_agg(n::text, ',') from check_refint`,
		answer: "1",
	},
	"seg": {
		prepare: `create extension if not exists seg;
			create table check_seg as select (n || ' .. ' || n || '.5')::seg as s from generate_series(1, 1000) n;
			create index on check_seg using gist (s)`,
		ask:    `select count(*)::text from check_seg where s && '500.1 .. 501.1'`,
		answer: "2",
	},
	"sslinfo": {
		prepare: `create extension if not exists sslinfo`,
		ask:     `select (ssl_is_used() is not null)::text`,
		answer:  "true",
	},
	"tablefunc": {
		prepare: `create extension if not exists tablefunc`,
		ask: `select concat_ws(',', a, b) from crosstab('values (1, ''a'', 10), (1, ''b'', 20) order by 1, 2')
			as t (n int, a int, b int)`,
		answer: "10,20",
	},
	"tcn": {
		prepare: `create extension if not exists tcn;
			create table check_tcn (n int primary key);
			create trigger tell after insert on check_tcn for each row execute function triggered_change_notification();
			insert into check_tcn values (1)`,
		ask:    `select count(*)::text from check_tcn`,
		answer: "1",
	},
	"tsm_system_rows": {
		prepare: `create extension if not exists tsm_system_rows;
			create table check_tsm_system_rows as select generate_series(1, 1000) as n`,
		ask:    `select count(*)::text from check_tsm_system_rows tablesample system_rows(10)`,
		answer: "10",
	},
	"tsm_system_time": {
		prepare: `create extension if not exists tsm_system_time;
			create table check_tsm_system_time as select generate_series(1, 1000) as n`,
		ask:    `select count(*)::text from check_tsm_system_time tablesample system_time(10000)`,
		answer: "1000",
	},
	"unaccent": {
		prepare: `create extension if not exists unaccent`,
		ask:     `select unaccent('Hôtel Škoda')`,
		answer:  "Hotel Skoda",
	},
	"uuid-ossp": {
		prepare: `create extension if not exists "uuid-ossp"`,
		ask:     `select uuid_generate_v5(uuid_ns_dns(), 'bunny.net')::text`,
		answer:  "87a83571-b57c-5f3e-b93f-b6cfe4a6c3d7",
	},
	"vector": {
		prepare: `create extension if not exists vector;
			create table check_vector as select n, array[n, 1000 - n, 7]::vector as v, array[n, 1000 - n, 7]::halfvec(3) as h
				from generate_series(1, 1000) n;
			alter table check_vector alter v type vector(3);
			create index on check_vector using hnsw (v vector_l2_ops);
			create index on check_vector using ivfflat (h halfvec_l2_ops) with (lists = 1)`,
		ask: `select (select n from check_vector order by v <-> '[500,500,7]' limit 1) || ' ' ||
			(select n from check_vector order by h <-> '[700,300,7]' limit 1)`,
		answer: "500 700",
	},
	"xml2": {
		prepare: `create extension if not exists xml2`,
		ask:     `select xpath_string('<a><b>42</b></a>', '/a/b')`,
		answer:  "42",
	},
}

// ExtensionNames lists the extensions that have a question.
func ExtensionNames() []string { return slices.Sorted(maps.Keys(questions)) }

// ExtensionSQL has the statements that install an extension with its test data, and an
// expression that is true for the known answer. It is for a test that has only psql.
func ExtensionSQL(name string) (prepare, good string) {
	q := questions[name]
	return q.prepare + ";\n", "coalesce((" + q.ask + ") = '" + strings.ReplaceAll(q.answer, "'", "''") + "', false)"
}

// PrepareExtensions installs extensions with their test data. A case calls it
// at its start, and the check asks the questions at the end.
func PrepareExtensions(ctx context.Context, dsn string, names ...string) error {
	c, err := connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	for _, name := range names {
		q, ok := questions[name]
		if !ok {
			return fmt.Errorf("extension %s has no question", name)
		}
		if _, err := c.Exec(ctx, q.prepare); err != nil {
			return fmt.Errorf("extension %s: %w", name, err)
		}
	}
	return nil
}

// askExtensions asks each installed extension in the main database.
func askExtensions(ctx context.Context, dsn string) (problems []string, _ error) {
	c, err := connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, "set enable_seqscan = off"); err != nil {
		return nil, err
	}
	// Postgres installs plpgsql itself, so it can be there without test data.
	installed, err := column(ctx, c, `select extname from pg_extension
		where extname <> 'plpgsql' or to_regproc('check_plpgsql') is not null order by extname`)
	if err != nil {
		return nil, err
	}
	for _, name := range installed {
		q, ok := questions[name]
		if !ok {
			problems = append(problems, name+" has no question with a known answer")
			continue
		}
		var answer *string
		if err := c.QueryRow(ctx, q.ask).Scan(&answer); err != nil {
			problems = append(problems, name+": "+err.Error())
		} else if answer == nil || *answer != q.answer {
			problems = append(problems, name+" gives a wrong answer")
		}
	}
	return problems, nil
}
