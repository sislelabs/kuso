package backup

import (
	"os"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// L-3: a function body with a line reading "COPY x FROM stdin;" put every
// dump filter into COPY-data mode until a "\." that never came, so the rest
// of the dump went through unfiltered and the restore failed. Only a COPY
// under a "Data for Name" header starts data.
func TestDumpFilters_FunctionBodyCOPY(t *testing.T) {
	t.Parallel()
	const dump = `--
-- Name: f(); Type: FUNCTION; Schema: public; Owner: proja_db
--

CREATE FUNCTION public.f() RETURNS void
    LANGUAGE sql
    AS $$
COPY public.notes FROM stdin;
$$;


ALTER FUNCTION public.f() OWNER TO proja_db;

--
-- Name: vector; Type: EXTENSION; Schema: -; Owner: -
--

CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;

--
-- Data for Name: notes; Type: TABLE DATA; Schema: public; Owner: proja_db
--

COPY public.notes (body) FROM stdin;
ALTER TABLE public.notes OWNER TO evil;
CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;
\.


--
-- Name: notes notes_pkey; Type: CONSTRAINT; Schema: public; Owner: proja_db
--

ALTER TABLE public.notes OWNER TO proja_db;
`
	run := func(script string, env ...string) string {
		t.Helper()
		cmd := testsh.Command(t, script)
		cmd.Stdin = strings.NewReader(dump)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("filter: %v", err)
		}
		return string(out)
	}
	const row = "COPY public.notes (body) FROM stdin;\nALTER TABLE public.notes OWNER TO evil;\nCREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;\n\\.\n"
	for name, tc := range map[string]struct {
		script string
		env    []string
		gone   []string
	}{
		"ownership": {pgOwnershipFilterShell + "\npg_ownership_filter", []string{"RESTORE_STRIP_OWNERSHIP=1"},
			[]string{"ALTER FUNCTION public.f() OWNER TO proja_db;", "ALTER TABLE public.notes OWNER TO proja_db;"}},
		"extensions": {stripExtsShell + "\nstrip_exts", []string{"EXTS= vector "},
			[]string{"--\n\nCREATE EXTENSION IF NOT EXISTS vector"}},
		"control plane": {ControlPlaneApplyShell + "\ncp_dump_filter", []string{"EXTS= vector "},
			[]string{"--\n\nCREATE EXTENSION IF NOT EXISTS vector"}},
	} {
		got := run(tc.script, tc.env...)
		for _, g := range tc.gone {
			if strings.Contains(got, g) {
				t.Errorf("%s: still has %q:\n%s", name, g, got)
			}
		}
		if !strings.Contains(got, row) || !strings.Contains(got, "AS $$\nCOPY public.notes FROM stdin;\n$$;") {
			t.Errorf("%s: lost the function body or the table's rows:\n%s", name, got)
		}
	}
}
