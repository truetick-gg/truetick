"use client";
import { useEffect } from "react";
import { captureUtm } from "@/lib/utm";

// Mounted once in the root layout: remembers the landing URL's campaign tags
// for the signup form (see lib/utm.ts). Renders nothing.
export function UtmCapture() {
  useEffect(() => {
    captureUtm(window.location.search);
  }, []);
  return null;
}
