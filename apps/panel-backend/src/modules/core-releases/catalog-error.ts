export class CatalogError extends Error {
  constructor(readonly status: number, message: string) { super(message); }
  get statusCode() { return this.status; }
}
export const ensure = (ok: unknown, message: string, status = 400): void => {
  if (!ok) throw new CatalogError(status, message);
};
