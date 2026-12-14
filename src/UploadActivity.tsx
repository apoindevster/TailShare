import { formatBytes } from "./lib/model";
import {
  UPLOAD_HISTORY_LIMIT,
  type UploadActivity as Activity,
} from "./lib/upload-activity";

const labels = { sending: "Sending", sent: "Sent", interrupted: "Interrupted" };

export function UploadActivity({ activity }: { activity: Activity }) {
  const active = activity.transfers.filter((t) => t.state === "sending").length;
  return (
    <section className="upload-activity" aria-labelledby="upload-heading">
      <div className="upload-heading">
        <h2 id="upload-heading">Uploads</h2>
        <span role="status">
          {active ? `${active} active` : "No active uploads"}
        </span>
      </div>
      {activity.transfers.length ? (
        <>
          <ol
            className="upload-list"
            aria-label="Outgoing file transfers"
            tabIndex={0}
          >
            {activity.transfers.map((transfer) => {
              const done = transfer.state === "sent";
              const value = transfer.total ? transfer.bytes : done ? 1 : 0;
              const maximum = Math.max(1, transfer.total);
              const percentage = Math.floor((value / maximum) * 100);
              return (
                <li
                  key={transfer.id}
                  className={`upload-row is-${transfer.state}`}
                >
                  <div className="upload-name" title={transfer.entry.path}>
                    {transfer.entry.path}
                  </div>
                  <div className="upload-meta">
                    <span>
                      Recipient {transfer.recipient} ·{" "}
                      <strong>{labels[transfer.state]}</strong>
                      {!!transfer.resumedFrom && " · Resumed"}
                    </span>
                    <span>
                      {formatBytes(transfer.bytes)} /{" "}
                      {formatBytes(transfer.total)} · {percentage}%
                    </span>
                  </div>
                  <progress
                    value={value}
                    max={maximum}
                    aria-label={`${transfer.entry.path} to recipient ${transfer.recipient}`}
                    aria-valuetext={`${labels[transfer.state]}: ${formatBytes(transfer.bytes)} of ${formatBytes(transfer.total)}`}
                  />
                </li>
              );
            })}
          </ol>
          <p className="upload-help">
            Active uploads and up to {UPLOAD_HISTORY_LIMIT} recent files.
            Recipient numbers identify visits, including automatic reconnects.
            Interrupted attempts may be followed by a resumed upload. Sent means
            handed to the connection; saving and verification finish on the
            recipient’s device.
          </p>
        </>
      ) : (
        <p className="upload-help">
          Waiting for a recipient to download. Their file requests will appear
          here.
        </p>
      )}
    </section>
  );
}
