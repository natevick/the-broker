export class RequestIds {
  private last: number;
  private readonly base: number;

  constructor(startMs: number = Date.now()) {
    if (!Number.isSafeInteger(startMs) || startMs < 0) throw new Error("request id seed must be a non-negative safe integer");
    this.base = startMs;
    this.last = startMs;
  }

  next(): number {
    this.last += 1;
    if (!Number.isSafeInteger(this.last)) throw new Error("request id space exhausted");
    return this.last;
  }

  get issued(): number {
    return this.last - this.base;
  }
}
