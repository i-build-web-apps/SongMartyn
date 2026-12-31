import { useEffect, useState } from 'react';

const NOTE_PATH =
  'M18 3a1 1 0 00-1.196-.98l-10 2A1 1 0 006 5v9.114A4.369 4.369 0 005 14c-1.657 0-3 .895-3 2s1.343 2 3 2 3-.895 3-2V7.82l8-1.6v5.894A4.37 4.37 0 0015 12c-1.657 0-3 .895-3 2s1.343 2 3 2 3-.895 3-2V3z';

interface SongThumbnailProps {
  src?: string;
  alt?: string;
  /** Extra classes for the <img> (e.g. opacity while downloading). */
  className?: string;
}

/**
 * Song artwork that fills its parent box (which should be sized and
 * `overflow-hidden`). Renders the preview image when one exists and loads;
 * otherwise a gradient placeholder with a music note — so audio-only songs
 * (MP3, CDG) and broken image URLs never show up as an empty black square.
 */
export function SongThumbnail({ src, alt = '', className = '' }: SongThumbnailProps) {
  const [failed, setFailed] = useState(false);
  useEffect(() => setFailed(false), [src]);

  if (src && !failed) {
    return (
      <img
        src={src}
        alt={alt}
        loading="lazy"
        className={`w-full h-full object-cover ${className}`}
        onError={() => setFailed(true)}
      />
    );
  }

  return (
    <div className="w-full h-full bg-gradient-to-br from-indigo-deep via-matte-gray to-purple-900/60 flex items-center justify-center">
      <svg className="w-1/2 h-1/2 text-yellow-neon/70" fill="currentColor" viewBox="0 0 20 20" aria-hidden="true">
        <path d={NOTE_PATH} />
      </svg>
    </div>
  );
}
