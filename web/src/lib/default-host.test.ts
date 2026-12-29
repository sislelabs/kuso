import { describe, expect, it } from "vitest";
import { defaultServiceHost, envGroupServiceHost } from "./default-host";

describe("defaultServiceHost", () => {

  it("puts the service directly under a project base domain", () => {
    expect(defaultServiceHost("web", "shop", "shop.example.com", "kuso.example.com")).toBe(
      "web.shop.example.com"
    );
  });
});

// r5 ux L6: the New environment dialog predicted ux5-app-staging.ux5-app.…
// for a service named after its project; the server makes staging-ux5-app.…
describe("envGroupServiceHost", () => {
  it("follows the server's buildEnvHost", () => {
    expect(envGroupServiceHost("ux5-app", "ux5-app", "staging", "", "kuso.localhost")).toBe("staging-ux5-app.kuso.localhost");
    expect(envGroupServiceHost("web", "shop", "staging", "", "kuso.example.com")).toBe("web-staging.shop.kuso.example.com");
    expect(envGroupServiceHost("web", "shop", "qa", "shop.example.com", "kuso.example.com")).toBe("web-qa.shop.example.com");
    expect(envGroupServiceHost("shop", "shop", "qa", "shop.example.com", "kuso.example.com")).toBe("qa-shop.shop.example.com");
  });
});
