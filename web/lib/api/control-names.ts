// #3344 — what names each control, superseded versions included. The
// controls list is active versions only, so a screen holding the id of an
// older version resolves it here.

import { apiFetch, bffControlFetch } from "./_shared";

export interface ControlName {
  id: string;
  title: string;
  scf_id: string;
  bundle_id: string;
  org_control_id: string;
}

export interface ControlNamesResponse {
  controls: ControlName[];
}

export async function getControlNames(
  bearer: string,
): Promise<ControlNamesResponse> {
  const res = await apiFetch(`/v1/controls/names`, bearer);
  return (await res.json()) as ControlNamesResponse;
}

export function fetchControlNames(): Promise<ControlNamesResponse> {
  return bffControlFetch<ControlNamesResponse>(`/api/controls/names`);
}
