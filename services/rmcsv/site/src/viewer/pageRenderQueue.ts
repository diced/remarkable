interface Job {
  priority: number;
  draw: () => Promise<void>;
}

// Bound concurrent browser rasterization. Start speculative work one page at a
// time once the visible sheets finish, leaving a slot available on a scroll.
export class PageRenderQueue {
  private pending = new Set<Job>();
  private running = new Set<Job>();

  request(priority: number, draw: Job['draw']) {
    const job = { priority, draw };
    this.pending.add(job);
    // All sheets from this React commit can register before we pick the first.
    queueMicrotask(() => this.pump());
    return {
      setPriority: (value: number) => {
        if (!this.pending.has(job) || job.priority === value) return;
        job.priority = value;
        queueMicrotask(() => this.pump());
      },
      cancel: () => {
        this.pending.delete(job);
      },
    };
  }

  private pump() {
    while (this.running.size < 2) {
      let next: Job | undefined;
      for (const job of this.pending) {
        if (!next || job.priority < next.priority) next = job;
      }
      if (!next || (next.priority > 0 && this.running.size > 0)) return;
      this.pending.delete(next);
      this.running.add(next);
      const started = next;
      void started.draw().finally(() => {
        this.running.delete(started);
        this.pump();
      });
    }
  }
}
