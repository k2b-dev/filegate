/** Use pathBytes from an entry to round-trip filenames outside UTF-8. */
export type Path = string | { pathBytes: string };
export interface Node {
  path: string;
  pathBytes?: string;
  directory: boolean;
  type: "directory" | "file" | "symlink" | "special";
  uid: number;
  gid: number;
  mode: string;
  size: number;
  modified: string;
}
export interface Page {
  incomplete?: boolean;
  reason?: "permission" | "changed" | "limit" | "timeout";
  skipped?: number;
  items: Node[];
  next?: number;
}
export interface ListingOptions {
  sort?: "name" | "size" | "modified";
  order?: "asc" | "desc";
  type?: Node["type"];
  limit?: number;
  offset?: number;
}
export interface System {
  version: string;
  readOnly: boolean;
  execution: boolean;
  direct: boolean;
  tus: boolean;
  maintenanceError?: string;
}
export interface ExecutionIdentity {
  uid: number;
  gid: number;
  groups?: number[];
}
export type ACLScope = "access" | "default";
export interface ACLEntry {
  tag: "owner" | "user" | "owningGroup" | "group" | "mask" | "other";
  id?: number;
  permissions: string;
}
export interface ACL {
  entries: ACLEntry[];
}
export interface Ownership {
  uid?: number;
  gid?: number;
  mode?: string;
  dirMode?: string;
}
export interface DirectoryOptions {
  ownership?: Ownership;
  acl?: { access?: ACL; default?: ACL };
}
export interface LeaseOptions {
  expiresIn?: number;
}
export interface WriteOptions extends LeaseOptions {
  ownership?: Ownership;
  accessACL?: ACL;
  overwrite?: boolean;
}
export interface DirectURL {
  url: string;
  method: "PUT" | "GET" | "PATCH";
  expires: string;
}
export interface Created extends DirectURL {
  id: string;
  uploadExpires: string;
}
export interface Upload {
  id: string;
  offset: number;
  size: number;
  expires: string;
}
export interface Failure {
  error: string;
  message: string;
  completed?: number;
}
export interface StreamEntry {
  entry?: Node;
  done?: boolean;
  failure?: Failure;
}
