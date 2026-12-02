export function isPaddleConfigured(): boolean {
  return !!process.env.NEXT_PUBLIC_PADDLE_CLIENT_TOKEN;
}

export function paddleConfig() {
  return {
    token: process.env.NEXT_PUBLIC_PADDLE_CLIENT_TOKEN ?? "",
    environment: (process.env.NEXT_PUBLIC_PADDLE_ENV === "production" ? "production" : "sandbox") as "production" | "sandbox",
  };
}
