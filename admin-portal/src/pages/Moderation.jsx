import { useCallback, useEffect, useState } from 'react';
import { getFlaggedReports, resolveFlaggedReport } from '../api/client';

const PAGE_SIZE = 50;

export default function Moderation() {
  const [reports, setReports] = useState([]);
  const [offset, setOffset] = useState(0);
  const [loading, setLoading] = useState(true);
  const [pendingId, setPendingId] = useState(null);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const response = await getFlaggedReports(offset);
      setReports(response.data);
    } catch {
      setError('Could not load flagged reports. Check your connection and try again.');
    } finally {
      setLoading(false);
    }
  }, [offset]);

  useEffect(() => { load(); }, [load]);

  const resolve = async (report) => {
    if (!window.confirm('Remove this report from the map?')) return;
    setPendingId(report.id);
    setError('');
    try {
      await resolveFlaggedReport(report.kind, report.id);
      await load();
    } catch {
      setError('Could not remove the report. It may already have been resolved; refresh and try again.');
    } finally {
      setPendingId(null);
    }
  };

  return (
    <div>
      <h1 className="text-3xl font-bold text-gray-900">Flagged reports</h1>
      <p className="mt-2 mb-8 text-gray-600">Review active reports that other drivers marked incorrect. Removing a report hides it from the map.</p>
      {error && (
        <div role="alert" className="mb-5 rounded-lg border border-red-200 bg-red-50 p-4 text-red-800">
          <p>{error}</p>
          <button type="button" onClick={load} className="mt-2 font-medium underline">Try again</button>
        </div>
      )}
      {loading ? <p role="status" className="text-gray-600">Loading flagged reports…</p> : (
        <>
          {reports.length === 0 ? <p className="rounded-lg bg-white p-6 text-gray-600">No flagged reports on this page.</p> : (
            <div className="overflow-x-auto rounded-lg bg-white shadow">
              <table className="min-w-full text-left text-sm">
                <thead className="bg-gray-50 text-gray-600"><tr>
                  <th scope="col" className="px-5 py-3">Report</th><th scope="col" className="px-5 py-3">Location</th>
                  <th scope="col" className="px-5 py-3">Checks</th><th scope="col" className="px-5 py-3">Created</th><th scope="col" className="px-5 py-3">Action</th>
                </tr></thead>
                <tbody className="divide-y divide-gray-200">
                  {reports.map((report) => (
                    <tr key={`${report.kind}-${report.id}`}>
                      <td className="px-5 py-4 text-gray-900"><span className="block font-medium capitalize">{report.kind === 'parking' ? 'Open parking' : report.description}</span><span className="text-gray-500">{report.kind === 'parking' ? report.description : 'Enforcement'}</span></td>
                      <td className="px-5 py-4 text-gray-700">{Number(report.latitude).toFixed(4)}, {Number(report.longitude).toFixed(4)}</td>
                      <td className="px-5 py-4 text-gray-700">{report.flagged_count} incorrect · {report.verified_by_count} confirmed</td>
                      <td className="px-5 py-4 text-gray-700">{new Date(report.created_at).toLocaleString()}</td>
                      <td className="px-5 py-4"><button type="button" disabled={pendingId !== null} onClick={() => resolve(report)} className="min-h-11 rounded-md border border-red-300 px-3 font-medium text-red-700 hover:bg-red-50 disabled:opacity-50">{pendingId === report.id ? 'Removing…' : 'Remove'}</button></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <div className="mt-5 flex items-center gap-3">
            <button type="button" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))} className="min-h-11 rounded-md border border-gray-300 px-4 text-gray-700 disabled:opacity-50">Previous</button>
            <span className="text-sm text-gray-600">Page {offset / PAGE_SIZE + 1}</span>
            <button type="button" disabled={reports.length < PAGE_SIZE} onClick={() => setOffset(offset + PAGE_SIZE)} className="min-h-11 rounded-md border border-gray-300 px-4 text-gray-700 disabled:opacity-50">Next</button>
          </div>
        </>
      )}
    </div>
  );
}
