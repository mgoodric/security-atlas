import { describe, expect, it } from "vitest";

import {
  frameworkFilterOptions,
  namesNoFramework,
  resolveFrameworkFilter,
  unloadedFrameworkOptions,
} from "./framework-filter";

const fw = (slug: string, name: string, own = false) => ({
  id: `${slug}-${own}`,
  slug,
  name,
  issuer: "test",
  organisation_owned: own,
});

const loaded = [
  fw("soc2", "SOC 2"),
  fw("pcidss", "PCI DSS v4.0"),
  fw("hipaa_security_rule", "HIPAA Security Rule"),
  fw("scf", "Secure Controls Framework"),
  fw("org-house-rules", "House rules", true),
];

describe("frameworkFilterOptions", () => {
  it("lists the loaded and own frameworks and nothing else", () => {
    expect(frameworkFilterOptions(loaded, ["scf"]).map((o) => o.value)).toEqual(
      ["all", "hipaa_security_rule", "org-house-rules", "pcidss", "soc2"],
    );
  });

  it("lists a shared slug once, under the organisation's name", () => {
    const got = frameworkFilterOptions([
      fw("soc2", "Our SOC 2", true),
      fw("soc2", "SOC 2"),
    ]);
    expect(got).toEqual([
      { value: "all", label: "All frameworks" },
      { value: "soc2", label: "Our SOC 2" },
    ]);
  });
});

describe("resolveFrameworkFilter", () => {
  const options = frameworkFilterOptions(loaded);

  it("keeps a loaded slug, including an own framework", () => {
    expect(resolveFrameworkFilter("soc2", options)).toBe("soc2");
    expect(resolveFrameworkFilter("org-house-rules", options)).toBe(
      "org-house-rules",
    );
  });

  it("reads old fixed-list values as the bundled slug", () => {
    expect(resolveFrameworkFilter("pci_dss", options)).toBe("pcidss");
    expect(resolveFrameworkFilter("hipaa", options)).toBe(
      "hipaa_security_rule",
    );
    expect(resolveFrameworkFilter("pci_dss")).toBe("pcidss");
  });

  it("keeps an old value that is itself a loaded slug", () => {
    expect(resolveFrameworkFilter("hipaa", [{ value: "hipaa" }])).toBe("hipaa");
  });

  it("widens to all for a framework that is not loaded", () => {
    expect(resolveFrameworkFilter("gdpr", options)).toBe("all");
    expect(resolveFrameworkFilter("gdpr")).toBe("gdpr");
    expect(resolveFrameworkFilter("", options)).toBe("all");
  });
});

describe("unloadedFrameworkOptions", () => {
  it("shows the value in force while the list is pending or failed", () => {
    expect(unloadedFrameworkOptions("soc2")).toContainEqual({
      value: "soc2",
      label: "soc2",
    });
    expect(unloadedFrameworkOptions("all")).toHaveLength(1);
  });
});

describe("namesNoFramework", () => {
  const options = frameworkFilterOptions(loaded);

  it("is true only for a value the loaded list cannot show", () => {
    expect(namesNoFramework("gdpr", options)).toBe(true);
    expect(namesNoFramework("pci_dss", options)).toBe(false);
    expect(namesNoFramework("soc2", options)).toBe(false);
    expect(namesNoFramework("all", options)).toBe(false);
    expect(namesNoFramework("", options)).toBe(false);
  });
});
