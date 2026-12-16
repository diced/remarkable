export type DrawPage = (signal: AbortSignal) => Promise<void>;

interface Job {
  priority: number;
  draw: () => Promise<void>;
}

// Bound concurrent browser rasterization. Start speculative work one page at a
// time once the visible sheets finish, leaving a slot available on a scroll.
export class PageRenderQueue {
  private pending = new Set<Job>();
  private running = 0;
  private scheduled = false;

  request(priority: number, draw: DrawPage) {
    const controller = new AbortController();
    const job = { priority, draw: () => draw(controller.signal) };
    this.pending.add(job);
    // All sheets from this React commit can register before we pick the first.
    this.schedule();
    return {
      setPriority: (value: number) => {
        if (!this.pending.has(job) || job.priority === value) return;
        job.priority = value;
        this.schedule();
      },
      cancel: () => {
        if (this.pending.delete(job) && !this.pending.size)
          document.removeEventListener('visibilitychange', this.pump);
        controller.abort();
      },
    };
  }

  private schedule() {
    if (this.scheduled) return;
    this.scheduled = true;
    queueMicrotask(this.pump);
  }

  private pump = () => {
    this.scheduled = false;
    if (!this.pending.size) return;
    // Keep completed pixels across tab switches. Only unfinished queues need a wake-up.
    if (document.hidden) {
      document.addEventListener('visibilitychange', this.pump, { once: true });
      return;
    }
    while (this.running < 2) {
      let next: Job | undefined;
      for (const job of this.pending) {
        if (!next || job.priority < next.priority) next = job;
      }
      if (!next || (next.priority > 0 && this.running > 0)) return;
      this.pending.delete(next);
      this.running++;
      void next.draw().finally(() => {
        this.running--;
        this.schedule();
      });
    }
  };
}
