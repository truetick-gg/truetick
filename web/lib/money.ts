export function microsToUsd(micros: number): string {
  const neg = micros < 0;
  const dollars = Math.abs(micros) / 1_000_000;
  // Sub-cent amounts (metered accrual ticks) must not collapse to "$0.00" —
  // a ledger full of zeros reads as a bug on an honest-billing host.
  const text = dollars > 0 && dollars < 0.01 ? dollars.toFixed(4) : dollars.toFixed(2);
  return `${neg ? "-" : ""}$${text}`;
}
