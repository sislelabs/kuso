import { qrMatrix } from "@/lib/qr";

const QUIET = 4;

// QRCode draws text as a QR code. Always dark on white: scanners expect it
// in dark mode too. Renders nothing when the text is too long to encode.
export function QRCode({ value, label, size = 176 }: { value: string; label: string; size?: number }) {
  const m = qrMatrix(value);
  if (!m) return null;
  const n = m.length + QUIET * 2;
  const path = m
    .flatMap((row, r) => row.map((on, c) => (on ? `M${c + QUIET} ${r + QUIET}h1v1h-1z` : "")))
    .join("");
  return (
    <svg role="img" aria-label={label} width={size} height={size} viewBox={`0 0 ${n} ${n}`} shapeRendering="crispEdges" className="rounded-md">
      <rect width={n} height={n} className="fill-white" />
      <path d={path} className="fill-black" />
    </svg>
  );
}
