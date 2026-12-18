import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";

import { ClusterTable, JobsView, NetTest, Topology } from "./App";
import type { ClusterNode, Job } from "./api";

// These tests exist because a nil slice in Go arrives as null in JSON, and a
// component that reads .length on it takes the whole console down. The API now
// sends empty arrays, but the UI must survive a null anyway: a server one
// version behind must not blank the page.

// Without globals, testing-library does not register its own cleanup; two
// renders would otherwise share one document and match each other's nodes.
afterEach(cleanup);

describe("cluster views tolerate sparse data", () => {
  it("renders a node whose resources are null", () => {
    const nodes = [
      { node_id: "ABCDEFGHIJKLMNOP", current: true, reachable: true, resources: null },
    ] as unknown as ClusterNode[];

    render(<ClusterTable nodes={nodes} />);
    expect(screen.getByText(/ABCD-EFGH/)).toBeTruthy();
  });

  it("renders a node whose links are null", () => {
    const nodes = [
      { node_id: "ABCDEFGHIJKLMNOP", current: true, reachable: true, resources: [], links: null },
      { node_id: "QRSTUVWXYZ234567", current: false, reachable: false, resources: [], links: null },
    ] as unknown as ClusterNode[];

    const { container } = render(<Topology nodes={nodes} />);
    expect(container.querySelectorAll("circle").length).toBe(2);
    expect(container.querySelectorAll("line").length).toBe(0);
  });

  it("draws one edge per reported link, labelled with its transport", () => {
    const nodes = [
      {
        node_id: "AAAAAAAAAAAAAAAA",
        current: true,
        reachable: true,
        resources: [],
        links: [{ peer_id: "BBBBBBBBBBBBBBBB", mode: "quic" }],
      },
      { node_id: "BBBBBBBBBBBBBBBB", current: false, reachable: true, resources: [], links: [] },
    ] as unknown as ClusterNode[];

    const { container } = render(<Topology nodes={nodes} />);
    expect(container.querySelectorAll("line").length).toBe(1);
    expect(screen.getByText("quic")).toBeTruthy();
  });

  it("prefers a direct edge when both ends report the pair", () => {
    const nodes = [
      {
        node_id: "AAAAAAAAAAAAAAAA",
        current: true,
        reachable: true,
        resources: [],
        links: [{ peer_id: "BBBBBBBBBBBBBBBB", mode: "relay" }],
      },
      {
        node_id: "BBBBBBBBBBBBBBBB",
        current: false,
        reachable: true,
        resources: [],
        links: [{ peer_id: "AAAAAAAAAAAAAAAA", mode: "quic" }],
      },
    ] as unknown as ClusterNode[];

    const { container } = render(<Topology nodes={nodes} />);
    expect(container.querySelectorAll("line").length).toBe(1);
    expect(screen.getByText("quic")).toBeTruthy();
  });
});

describe("node list", () => {
  it("shows the name first and the id beneath it", () => {
    const nodes = [
      { node_id: "ABCDEFGHIJKLMNOP", name: "ct202", current: true, reachable: true, resources: [], addrs: ["192.168.84.202:3000"] },
    ] as unknown as ClusterNode[];

    render(<ClusterTable nodes={nodes} />);
    expect(screen.getByText("ct202")).toBeTruthy();
    expect(screen.getByText("ABCD-EFGH-IJKL-MNOP")).toBeTruthy();
  });

  it("shows the reported address", () => {
    const nodes = [
      { node_id: "ABCDEFGHIJKLMNOP", current: true, reachable: true, resources: [], addrs: ["192.168.84.202:3000"] },
    ] as unknown as ClusterNode[];

    render(<ClusterTable nodes={nodes} />);
    expect(screen.getByText("192.168.84.202:3000")).toBeTruthy();
  });

  it("shows a dash when a node reports no address", () => {
    const nodes = [
      { node_id: "ABCDEFGHIJKLMNOP", current: true, reachable: true, resources: [], addrs: null },
    ] as unknown as ClusterNode[];

    render(<ClusterTable nodes={nodes} />);
    expect(screen.getAllByText("—").length).toBeGreaterThan(0);
  });
});

describe("node console link", () => {
  it("links to the configured console url", () => {
    const nodes = [
      { node_id: "ABCDEFGHIJKLMNOP", current: true, reachable: true, resources: [], console_url: "http://192.168.84.115:13210/" },
    ] as unknown as ClusterNode[];

    render(<ClusterTable nodes={nodes} />);
    const link = screen.getByText("open") as HTMLAnchorElement;
    expect(link.getAttribute("href")).toBe("http://192.168.84.115:13210/");
  });

  it("shows a dash when no console url is configured", () => {
    const nodes = [
      { node_id: "QRSTUVWXYZ234567", current: false, reachable: true, resources: [] },
    ] as unknown as ClusterNode[];

    render(<ClusterTable nodes={nodes} />);
    expect(screen.queryByText("open")).toBeNull();
  });
});

describe("network test panel", () => {
  it("renders with no peers and disables start", () => {
    render(<NetTest nodes={[]} />);
    expect(screen.getByText("Network test")).toBeTruthy();
    const start = screen.getByText("start") as HTMLButtonElement;
    expect(start.disabled).toBe(true);
  });

  it("prefills the relay address from a public-entry resource", () => {
    const nodes = [
      { node_id: "AAAAAAAAAAAAAAAA", current: true, reachable: true, resources: [] },
      {
        node_id: "BBBBBBBBBBBBBBBB", current: false, reachable: true,
        resources: [{ id: "public-entry", kind: "net.public-entry", title: "", visibility: "peers", operations: [], params: { addresses: "relay.example:3000" } }],
      },
    ] as unknown as ClusterNode[];

    render(<NetTest nodes={nodes} />);
    const via = screen.getByDisplayValue("relay.example:3000") as HTMLInputElement;
    expect(via.value).toBe("relay.example:3000");
  });
});

describe("jobs view", () => {
  it("renders a job whose steps are null", () => {
    const jobs = [
      { id: "job-1", kind: "cluster_upgrade", state: "running", created_at: 0, updated_at: 0, steps: null },
    ] as unknown as Job[];

    render(<JobsView jobs={jobs} busy={false} onStart={() => {}} onCancel={() => {}} />);
    expect(screen.getByText("job-1")).toBeTruthy();
  });

  it("shows each step with its outcome", () => {
    const jobs = [
      {
        id: "job-2",
        kind: "cluster_upgrade",
        state: "done",
        created_at: 0,
        updated_at: 0,
        steps: [
          { idx: 0, node_id: "AAAAAAAAAAAAAAAA", kind: "peer", state: "done", detail: "upgraded", attempts: 1, updated_at: 0 },
        ],
      },
    ] as unknown as Job[];

    render(<JobsView jobs={jobs} busy={false} onStart={() => {}} onCancel={() => {}} />);
    expect(screen.getByText("upgraded")).toBeTruthy();
  });
});
