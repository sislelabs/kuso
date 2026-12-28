import type { Takeover } from "@/features/addons";

// TakeoverNote says which variables connecting `addon` moves away from the
// databases `service` reads them from now.
export function TakeoverNote({ service, addon, items }: { service: string; addon: string; items: readonly Takeover[] }) {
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
        Nothing is copied: {items.map((t) => t.from).join(" and ")} {items.length === 1 ? "keeps its" : "keep their"} data, and{" "}
        {service} stops using it.
      </p>
    </div>
  );
}
