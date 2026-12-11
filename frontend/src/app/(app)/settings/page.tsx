"use client";

import { ConfigPanel } from "@/components/settings/ConfigPanel";
import { ConnectChatGptPanel } from "@/components/settings/ConnectChatGptPanel";
import { RouterKeysPanel } from "@/components/settings/RouterKeysPanel";
import { SettingsPage, SettingsSection } from "@/components/settings/SettingsPage";

import { Bot, KeyRound, Settings as SettingsIcon } from "lucide-react";

export default function GeneralSettingsPage() {
  return (
    <SettingsPage href="/settings">
      <SettingsSection
        icon={<KeyRound className="size-4" />}
        title="Router API keys"
        description="Keys used to authenticate requests to this router."
      >
        <RouterKeysPanel />
      </SettingsSection>

      <SettingsSection
        icon={<Bot className="size-4" />}
        title="Connect ChatGPT (Codex)"
        description="Use your ChatGPT subscription for Codex requests through this router."
      >
        <ConnectChatGptPanel />
      </SettingsSection>

      <SettingsSection
        icon={<SettingsIcon className="size-4" />}
        title="Configuration"
        description="Runtime values set via environment variables."
      >
        <ConfigPanel />
      </SettingsSection>
    </SettingsPage>
  );
}
