# syntax=docker/dockerfile:1
FROM node:22-alpine AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .
# NEXT_PUBLIC_* are inlined at build time — pass them as build args
ARG NEXT_PUBLIC_PADDLE_CLIENT_TOKEN=
ARG NEXT_PUBLIC_PADDLE_ENV=sandbox
ARG NEXT_PUBLIC_DISCORD_INVITE=
ARG NEXT_PUBLIC_DISCORD_BOT_INVITE=
ARG NEXT_PUBLIC_UMAMI_WEBSITE_ID=
ARG NEXT_PUBLIC_CF_ENABLED=
ARG NEXT_PUBLIC_EMAIL_VERIFY=
ARG NEXT_PUBLIC_SENTRY_DSN=
ARG UMAMI_INTERNAL_URL=
ENV NEXT_PUBLIC_PADDLE_CLIENT_TOKEN=$NEXT_PUBLIC_PADDLE_CLIENT_TOKEN \
    NEXT_PUBLIC_PADDLE_ENV=$NEXT_PUBLIC_PADDLE_ENV \
    NEXT_PUBLIC_DISCORD_INVITE=$NEXT_PUBLIC_DISCORD_INVITE \
    NEXT_PUBLIC_DISCORD_BOT_INVITE=$NEXT_PUBLIC_DISCORD_BOT_INVITE \
    NEXT_PUBLIC_UMAMI_WEBSITE_ID=$NEXT_PUBLIC_UMAMI_WEBSITE_ID \
    NEXT_PUBLIC_CF_ENABLED=$NEXT_PUBLIC_CF_ENABLED \
    NEXT_PUBLIC_EMAIL_VERIFY=$NEXT_PUBLIC_EMAIL_VERIFY \
    NEXT_PUBLIC_SENTRY_DSN=$NEXT_PUBLIC_SENTRY_DSN \
    UMAMI_INTERNAL_URL=$UMAMI_INTERNAL_URL \
    REQUIRE_PUBLIC_LINKS=1
RUN npm run build

FROM node:22-alpine AS runtime
WORKDIR /app
ENV NODE_ENV=production HOSTNAME=127.0.0.1 PORT=3000
COPY --from=build /app/.next/standalone ./
COPY --from=build /app/.next/static ./.next/static
COPY --from=build /app/public ./public
# Dynamic OG route (app/s/[slug]/opengraph-image.tsx) reads this TTF at runtime;
# the standalone build does not trace it, so vendor it explicitly.
COPY --from=build /app/app/_fonts ./app/_fonts
EXPOSE 3000
CMD ["node", "server.js"]
