use gpui::{Context, Task};
use std::{
    cell::Cell,
    rc::Rc,
    time::{Duration, Instant},
};

/// One sleeping task per burst. Clearing the slot cancels it, including
/// when its owner (a reader or a signed-in session) goes away.
pub struct Debounce {
    deadline: Rc<Cell<Instant>>,
    task: Task<()>,
}

impl Debounce {
    pub fn schedule<T: 'static>(
        slot: &mut Option<Self>,
        delay: Duration,
        cx: &mut Context<T>,
        action: impl FnOnce(&mut T, &mut Context<T>) + 'static,
    ) {
        let next = Instant::now() + delay;
        if let Some(timer) = slot
            && !timer.task.is_ready()
        {
            timer.deadline.set(next);
            return;
        }
        let deadline = Rc::new(Cell::new(next));
        let due = deadline.clone();
        let task = cx.spawn(async move |owner, cx| {
            while let Some(wait) = due.get().checked_duration_since(Instant::now()) {
                cx.background_executor().timer(wait).await;
            }
            let _ = owner.update(cx, action);
        });
        *slot = Some(Self { deadline, task });
    }
}
