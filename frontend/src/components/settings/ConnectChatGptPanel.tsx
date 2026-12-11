"use client";

import { CopyBlock } from "@/components/CopyBlock";
import { Input } from "@/components/Input";
import { ErrorBanner } from "@/components/settings/shared";
import { api, type SubscriptionLoginStartResponse } from "@/lib/api";
import { Button } from "@/shared/components/molecules/Button";
import { Appearance, Intent } from "@/shared/components/types";

import { useState } from "react";

type Phase = "idle" | "starting" | "ready" | "completing" | "pending" | "connected";

function loginError(error: unknown): string {
  const message = error instanceof Error ? error.message : String(error);
  if (message.includes("installation_membership_required")) {
    return "The dashboard could not find an active member for this installation.";
  }
  if (message.includes("subscription_login_unavailable")) {
    return "Subscription login is unavailable. Enable subscription pools and try again.";
  }
  return message;
}

export function ConnectChatGptPanel() {
  const [phase, setPhase] = useState<Phase>("idle");
  const [started, setStarted] = useState<SubscriptionLoginStartResponse | null>(null);
  const [code, setCode] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [connectedAs, setConnectedAs] = useState<string | null>(null);

  async function start() {
    setPhase("starting");
    setError(null);
    setConnectedAs(null);
    try {
      const response = await api.subscriptionLogins.start();
      setStarted(response);
      setCode("");
      setPhase("ready");
    } catch (err) {
      setError(loginError(err));
      setPhase("idle");
    }
  }

  async function complete() {
    if (started == null) return;
    setPhase("completing");
    setError(null);
    try {
      const response = await api.subscriptionLogins.complete(started.login_token, code.trim());
      if (response.status === "pending") {
        setPhase("pending");
        return;
      }
      setConnectedAs(response.display_name ?? "ChatGPT connected");
      setPhase("connected");
    } catch (err) {
      setError(loginError(err));
      setPhase("ready");
    }
  }

  const busy = phase === "starting" || phase === "completing";

  return (
    <div className="flex flex-col gap-3">
      {error != null && <ErrorBanner>{error}</ErrorBanner>}

      {phase === "connected" ? (
        <div className="rounded-md border border-success/30 bg-success/5 p-3 text-xs text-success">
          Connected {connectedAs}. This ChatGPT subscription is now available to the router.
        </div>
      ) : (
        <>
          {started == null ? (
            <div>
              <Button onClick={start} disabled={busy} intent={Intent.Primary}>
                {phase === "starting" ? "Starting…" : "Connect ChatGPT"}
              </Button>
            </div>
          ) : (
            <div className="flex flex-col gap-3 rounded-lg border border-border-darker p-3">
              <div className="flex flex-col gap-1.5">
                <p className="text-xs font-medium text-foreground">
                  1. Open the sign-in page and enter this code
                </p>
                <a
                  href={started.verification_url}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="break-all text-xs text-wv-action underline underline-offset-2"
                >
                  {started.verification_url}
                </a>
                {started.user_code != null && started.user_code !== "" && (
                  <CopyBlock value={started.user_code} title="Copy sign-in code" />
                )}
              </div>

              <div className="flex flex-col gap-2 border-t border-border-darker pt-3">
                <Input
                  label="2. Authorization code (if shown)"
                  hint="Codex normally completes without a pasted code. After approving access, select Complete connection."
                  value={code}
                  onChange={event => setCode(event.target.value)}
                  autoComplete="off"
                  placeholder="Optional"
                />
                <div className="flex flex-wrap items-center gap-2">
                  <Button onClick={complete} disabled={busy} intent={Intent.Primary}>
                    {phase === "completing" ? "Completing…" : "Complete connection"}
                  </Button>
                  <Button appearance={Appearance.Hollow} onClick={start} disabled={busy}>
                    Start over
                  </Button>
                </div>
                {phase === "pending" && (
                  <p className="text-xs text-muted-foreground" role="status">
                    Still waiting for approval. Finish the ChatGPT sign-in, then select Complete
                    connection again.
                  </p>
                )}
              </div>
            </div>
          )}
        </>
      )}
    </div>
  );
}
