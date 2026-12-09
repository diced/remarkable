import { memo, useRef, useState, useLayoutEffect, type CSSProperties } from 'react';

import LocalPDFPreview, { type LocalPreviews } from './LocalPDFPreview';
import { fullCrop, type Page, type Source, type Crop } from './editorModel';

export const PagePreview = memo(function Preview({
  source,
  page,
  draft,
  queue,
}: {
  source: Source;
  page: Page;
  draft?: Crop;
  queue: LocalPreviews;
}) {
  const host = useRef<HTMLSpanElement>(null);
  const [aspect, setAspect] = useState(0.75);
  useLayoutEffect(() => {
    const el = host.current!;
    function measure() {
      const image = el.querySelector('img');
      if (image?.naturalWidth && image.naturalHeight) setAspect(image.naturalWidth / image.naturalHeight);
    }
    // A cached tablet thumbnail can be reattached after its load event.
    const observer = new MutationObserver(measure);
    observer.observe(el, { childList: true, subtree: true });
    el.addEventListener('load', measure, true);
    measure();
    return () => {
      observer.disconnect();
      el.removeEventListener('load', measure, true);
    };
  }, []);
  const crop = fullCrop(page, draft ?? page.crop);
  const x = crop.left / 100,
    y = crop.top / 100;
  const w = 1 - (crop.left + crop.right) / 100,
    h = 1 - (crop.top + crop.bottom) / 100;
  const imageStyle: CSSProperties = {
    width: 100 / w + '%',
    height: 100 / h + '%',
    left: (-100 * x) / w + '%',
    top: (-100 * y) / h + '%',
  };
  return (
    <span className='pdf-preview' ref={host} aria-hidden='true'>
      <span
        className='pdf-preview-clip'
        style={{ aspectRatio: (aspect * w) / h, width: `min(100cqw, ${((aspect * w) / h) * 100}cqh)` }}
      >
        <span className='pdf-preview-image' style={imageStyle} data-measure-only={page.note ? '' : undefined}>
          <LocalPDFPreview
            pdf={'doc' in source ? source.doc.preview : source.pdf}
            source={page.source}
            number={page.page}
            queue={queue}
          />
        </span>
        {page.note && <span className={'pdf-note ' + page.note} />}
      </span>
    </span>
  );
});
