// web/src/components/timeline/SessionSkeleton.tsx
import ParticleLogo from "./ParticleLogo";

/**
 * Conversation skeleton shown while a session's messages are being fetched
 * for the first time, rendering the Hoxi particle wordmark with a gentle wave shimmer.
 */
export function SessionSkeleton() {
  return (
    <div
      aria-busy="true"
      aria-live="polite"
      class="my-auto flex w-full flex-1 flex-col items-center justify-center py-8 select-none"
    >
      <ParticleLogo loading />
    </div>
  );
}
