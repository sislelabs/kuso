package backup

import (
	"os"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// DB-4: a restore into another addon runs as the destination's role, which
// cannot SET ROLE to the source's owner, so ownership and grants must be
// dropped; everything else, COPY data included, must pass byte-for-byte.
func TestPgOwnershipFilter(t *testing.T) {
	t.Parallel()
	const dump = `--
-- Name: notes; Type: TABLE; Schema: public; Owner: proja_db
--

CREATE TABLE public.notes (
    body text
);


ALTER TABLE public.notes OWNER TO proja_db;

--
-- Data for Name: notes; Type: TABLE DATA; Schema: public; Owner: proja_db
--

COPY public.notes (body) FROM stdin;
GRANT ALL ON TABLE public.notes TO evil;
ALTER TABLE public.notes OWNER TO evil;
\.


--
-- Name: f(); Type: FUNCTION; Schema: public; Owner: proja_db
--

CREATE FUNCTION public.f() RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
GRANT SELECT ON TABLE public.notes TO reader;
END $$;


ALTER FUNCTION public.f() OWNER TO proja_db;

--
-- Name: TABLE notes; Type: ACL; Schema: public; Owner: proja_db
--

GRANT SELECT ON TABLE public.notes TO reader;
REVOKE ALL ON TABLE public.notes FROM PUBLIC;

--
-- Name: DEFAULT PRIVILEGES FOR TABLES; Type: DEFAULT ACL; Schema: -; Owner: proja_db
--

ALTER DEFAULT PRIVILEGES FOR ROLE proja_db GRANT SELECT ON TABLES TO reader;
`
	run := func(strip string) string {
		cmd := testsh.Command(t, pgOwnershipFilterShell+"\npg_ownership_filter")
		cmd.Stdin = strings.NewReader(dump)
		cmd.Env = append(os.Environ(), "RESTORE_STRIP_OWNERSHIP="+strip)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("filter: %v", err)
		}
		return string(out)
	}
	if got := run(""); got != dump {
		t.Fatalf("in-place restore must not touch the dump; got:\n%s", got)
	}
	got := run("1")
	for _, gone := range []string{
		"ALTER TABLE public.notes OWNER TO proja_db;",
		"ALTER FUNCTION public.f() OWNER TO proja_db;",
		"GRANT SELECT ON TABLE public.notes TO reader;\nREVOKE",
		"ALTER DEFAULT PRIVILEGES",
	} {
		if strings.Contains(got, gone) {
			t.Errorf("filtered dump still has %q", gone)
		}
	}
	for _, kept := range []string{
		"COPY public.notes (body) FROM stdin;\nGRANT ALL ON TABLE public.notes TO evil;\nALTER TABLE public.notes OWNER TO evil;\n\\.\n",
		"BEGIN\nGRANT SELECT ON TABLE public.notes TO reader;\nEND $$;",
		"CREATE TABLE public.notes (",
	} {
		if !strings.Contains(got, kept) {
			t.Errorf("filtered dump lost %q; got:\n%s", kept, got)
		}
	}
}

// The SQL browser's roles are made on first use, so a rebuilt server has none
// and one GRANT to them failed the whole restore.
func TestStripRoleGrants(t *testing.T) {
	t.Parallel()
	const dump = `-- Name: notes; Type: TABLE; Schema: public; Owner: kuso
CREATE TABLE public.notes (body text);
COPY public.notes (body) FROM stdin;
GRANT SELECT ON TABLE public.notes TO kuso_reader;
\.
-- Name: TABLE notes; Type: ACL; Schema: public; Owner: kuso
GRANT SELECT ON TABLE public.notes TO app_reader;
GRANT SELECT ON TABLE public.notes TO kuso_reader;
GRANT SELECT,INSERT ON TABLE public.notes TO kuso_browser;
-- Name: DEFAULT PRIVILEGES FOR TABLES; Type: DEFAULT ACL; Schema: -; Owner: kuso
ALTER DEFAULT PRIVILEGES FOR ROLE kuso GRANT SELECT ON TABLES TO kuso_reader;
`
	for missing, dropped := range map[string][]string{
		"": nil,
		"kuso_reader|kuso_pitr": {"\\.\n", "GRANT SELECT ON TABLE public.notes TO kuso_reader;\n",
			"ALTER DEFAULT PRIVILEGES FOR ROLE kuso GRANT SELECT ON TABLES TO kuso_reader;\n"},
	} {
		want := dump
		if dropped != nil {
			head, tail, _ := strings.Cut(dump, dropped[0])
			for _, d := range dropped[1:] {
				tail = strings.Replace(tail, d, "", 1)
			}
			want = head + dropped[0] + tail
		}
		cmd := testsh.Command(t, stripRoleGrantsShell+"\nstrip_role_grants")
		cmd.Stdin = strings.NewReader(dump)
		cmd.Env = append(os.Environ(), "NO_ROLES="+missing)
		out, err := cmd.Output()
		if err != nil || string(out) != want {
			t.Errorf("without %q: %v\ngot:\n%s\nwant:\n%s", missing, err, out, want)
		}
	}
}

// A dump's preamble loses the settings an older server rejects; a row that
// reads exactly like one of them is data.
func TestStripPreambleGUCs(t *testing.T) {
	t.Parallel()
	const data = `--
-- Name: notes; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.notes (body text);

COPY public.notes (body) FROM stdin;
SET lock_timeout = 0;
SET transaction_timeout = 0;
\.
`
	cmd := testsh.Command(t, StripPreambleGUCsShell+"\nstrip_preamble_gucs")
	cmd.Stdin = strings.NewReader("SET statement_timeout = 0;\nSET lock_timeout = 0;\nSET idle_session_timeout = 0;\nSET transaction_timeout = 0;\nSET client_encoding = 'UTF8';\nDROP TABLE IF EXISTS public.notes;\n" + data)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := "SET statement_timeout = 0;\nSET client_encoding = 'UTF8';\nDROP TABLE IF EXISTS public.notes;\n" + data; string(out) != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
}
