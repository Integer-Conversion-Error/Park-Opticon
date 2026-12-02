import { useEffect, useState } from 'react';
import { UsersIcon, MapPinIcon, ExclamationTriangleIcon, TicketIcon } from '@heroicons/react/24/outline';
import { getDashboard } from '../api/client';

export default function Dashboard() {
  const [stats, setStats] = useState(null);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);

  const loadStats = async () => {
    setLoading(true);
    setError('');
    try {
      const response = await getDashboard();
      setStats(response.data);
    } catch {
      setError('Could not load the dashboard. Check your connection and try again.');
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => { loadStats(); }, []);

  const statCards = stats ? [
    { name: 'Total users', value: stats.total_users, icon: UsersIcon, color: 'bg-blue-500' },
    { name: 'Parking spot reports', value: stats.total_parking_spots, icon: MapPinIcon, color: 'bg-green-600' },
    { name: 'Active alerts', value: stats.active_alerts, icon: ExclamationTriangleIcon, color: 'bg-yellow-600' },
    { name: 'Total reports', value: stats.total_reports, icon: TicketIcon, color: 'bg-purple-600' },
  ] : [];

  return (
    <div>
      <h1 className="text-3xl font-bold text-gray-900 mb-8">Dashboard</h1>
      {loading && <p role="status" className="text-gray-600">Loading dashboard…</p>}
      {!loading && error && (
        <div role="alert" className="rounded-lg border border-red-200 bg-red-50 p-4 text-red-800">
          <p>{error}</p>
          <button type="button" onClick={loadStats} className="mt-3 font-medium underline">Try again</button>
        </div>
      )}
      {!loading && !error && (
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-6">
          {statCards.map((stat) => (
            <div key={stat.name} className="bg-white rounded-lg shadow p-6">
              <div className="flex items-center justify-between gap-4">
                <div>
                  <p className="text-sm font-medium text-gray-600">{stat.name}</p>
                  <p className="text-3xl font-bold text-gray-900 mt-2">{stat.value.toLocaleString()}</p>
                </div>
                <div className={`${stat.color} p-3 rounded-lg`}><stat.icon className="w-6 h-6 text-white" aria-hidden="true" /></div>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
