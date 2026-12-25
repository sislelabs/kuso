"use client";

import { Github } from "lucide-react";
import { Button } from "@/components/ui/button";
import { useAuthMethods } from "../hooks";
import { ssoStartPath } from "../sso";

function startSSO(provider: "github" | "oauth2") {
  window.location.href = ssoStartPath(provider, window.location.href);
}

export function SocialButtons() {
  const { data } = useAuthMethods();
  if (!data) return null;
  if (!data.github && !data.oauth2) return null;
  return (
    <div className="space-y-2">
      {data.github && (
        <Button
          variant="outline"
          className="w-full"
          onClick={() => {
            startSSO("github");
          }}
          type="button"
        >
          <Github className="h-4 w-4" />
          Continue with GitHub
        </Button>
      )}
      {data.oauth2 && (
        <Button
          variant="outline"
          className="w-full"
          onClick={() => {
            startSSO("oauth2");
          }}
          type="button"
        >
          Continue with SSO
        </Button>
      )}
    </div>
  );
}
