import type { Takeover } from "@/features/addons";
import { listNames } from "@/components/service/overlay/settings/deletePlan";

// TakeoverNote says which variables connecting `addon` moves away from the
// databases `service` reads them from now.
export function TakeoverNote({ service, addon, items }: { service: string; addon: string; items: readonly Takeover[] }) {
  const left = items.filter((t) => !t.partial).map((t) => t.from);
  const partly = items.filter((t) => t.partial).map((t) => t.from);
  return (
    <div className="space-y-1.5">
      {items.map((t) => (
        <div key={t.from}>
          <p>
            <b className="font-mono font-medium text-[var(--text-primary)]">{service}</b> will read these from{" "}
            <b className="font-mono font-medium text-[var(--text-primary)]">{addon}</b> instead of{" "}
            <b className="font-mono font-medium text-[var(--text-primary)]">{t.from}</b>:
          </p>
          <p className="break-words font-mono text-xs text-[var(--text-primary)]">{t.keys.join(", ")}</p>
        </div>
      ))}
      <p>
        Nothing is copied: {listNames(items.map((t) => t.from))} {items.length === 1 ? "keeps its" : "keep their"} data.
        {left.length > 0 && ` ${service} stops using ${listNames(left)}.`}
        {partly.length > 0 && ` ${service} still reads its other variables from ${listNames(partly)}.`}
      </p>
    </div>
  );
}
