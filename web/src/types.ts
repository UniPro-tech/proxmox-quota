export interface Allocation {
  vms: number;
  vcpu: number;
  memoryMiB: number;
  diskBytes: number;
}
export interface Quota {
  limit: Allocation;
  used: Allocation;
  reserved: Allocation;
  remaining: Allocation;
}
export interface User {
  id: number;
  issuer: string;
  subject: string;
  name: string;
  role: "admin" | "user";
  lastSeen: string;
  quota: Quota;
}
export interface VM {
  id: number;
  ownerId: number;
  owner: string;
  node: string;
  name: string;
  state: "pending" | "active";
  power: string;
  allocation: Allocation;
  busy: boolean;
}
export interface Operation {
  id: number;
  vmId?: number;
  ownerId: number;
  actor: string;
  action: string;
  state: string;
  message: string;
  upid?: string;
  createdAt: string;
  updatedAt: string;
}
export interface Storage {
  id: string;
  type: string;
  content: string[];
  shared: boolean;
}
export interface NodeInfo {
  id: string;
  kvmUnavailable: boolean;
  storage: Storage[];
  networks: string[];
  isos: string[];
  templates: { id: number; name: string }[];
}
export interface Catalog {
  version: string;
  nodes: NodeInfo[];
}
export interface Resource {
  kind: "node" | "storage" | "network" | "iso" | "template";
  node: string;
  id: string;
}
export interface Policy {
  revision: number;
  entries: Resource[];
}
export interface Disk {
  slot: string;
  volume: string;
  storage: string;
  kind: "disk" | "unused" | "iso" | "firmware" | "cloud-init";
  bytes: number;
  movable: boolean;
}
export interface NIC {
  slot: string;
  bridge: string;
  model: string;
  mac: string;
  firewall: boolean;
}
export interface FirewallRule {
  pos: number;
  type: string;
  action: string;
  proto: string;
  source: string;
  dest: string;
  dport: string;
  enable: boolean;
  digest: string;
  editable: boolean;
}
export interface Detail extends VM {
  status: {
    cpu: number;
    mem: number;
    maxmem: number;
    disk: number;
    maxdisk: number;
    diskread: number;
    diskwrite: number;
    netin: number;
    netout: number;
    uptime: number;
  };
  bios: string;
  softwareEmulation: boolean;
  boot: string[];
  desired: Allocation;
  pending: boolean;
  disks: Disk[];
  nics: NIC[];
  cloud: {
    drive: string;
    username: string;
    sshKeys: string;
    ip: string;
    gateway: string;
    dns: string;
  };
  firewall: {
    enabled: boolean;
    policyIn: string;
    policyOut: string;
    rules: FirewallRule[];
  };
  capabilities: {
    clone: boolean;
    moveDisk: boolean;
    console: boolean;
    firewall: boolean;
    migration: string[];
  };
}
export interface Point {
  time: number;
  cpu: number | null;
  mem: number | null;
  netin: number | null;
  netout: number | null;
  diskread: number | null;
  diskwrite: number | null;
}
