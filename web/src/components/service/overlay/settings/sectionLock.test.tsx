import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { Layers3 } from "lucide-react";
import { Section, SettingsSaveProvider, type SettingsSaveApi } from "./_primitives";

function render(id: string, canWrite: boolean): string {
  const api: SettingsSaveApi = {
    canWrite,
    status: () => ({ mode: "staged", dirty: false, saving: false, saved: false, error: null }),
    save: () => {},
    discard: () => {},
  };
  return renderToStaticMarkup(
    <SettingsSaveProvider value={api}>
      <Section id={id} title="t" icon={Layers3}>
        <input aria-label="field" />
      </Section>
    </SettingsSaveProvider>,
  );
}

// An editor under the production rule (or a viewer) saw 36 of 41 settings
// enabled; typing staged a change nobody could deploy.
describe("Section", () => {
  it("is read-only for a caller who may not change the service", () => {
    expect(render("scale", false)).toContain("<fieldset disabled=");
    expect(render("scale", true)).not.toContain("disabled");
  });
  it("leaves volumes to its own gate: it also runs the environment's backups", () => {
    expect(render("volumes", false)).not.toContain("<fieldset disabled=");
  });
});
