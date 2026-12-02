// How buyers can pay, in the words every surface uses. The source of truth is
// Paddle → Checkout → Checkout settings, not code: checked 2026-09-22, cards
// plus PayPal, Google Pay, Apple Pay (and Bancontact, Belgium-only, not named
// here) are switched on. Paddle picks which to show per country, currency and
// device (developer.paddle.com/concepts/payment-methods/overview), so the long
// form says so. Turning a method off in Paddle means editing this file.
export const PAY_METHODS_SHORT = "card or PayPal";

export const PAY_METHODS_LONG =
  "Card, PayPal, Google Pay or Apple Pay via Paddle. Checkout shows the ones available in your country and on your device.";
