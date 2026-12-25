// One "label — value" line of a detail page's card. The label keeps its width and a long value (an image
// with its digest, a claim's volume name) wraps inside the card: wrapping adds no characters, so what is
// selected and copied is the value as it is.
export function DetailRow({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex items-baseline justify-between gap-4">
      <span className="shrink-0 text-xs text-text-muted">{label}</span>
      <span className="min-w-0 text-right font-mono text-xs wrap-anywhere">
        {value}
      </span>
    </div>
  );
}
