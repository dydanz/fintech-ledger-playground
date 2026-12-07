import { useEffect, type ReactNode } from 'react';
import { Route, Routes, useNavigate } from 'react-router';
import { Layout } from './components/Layout';
import { Monitor } from './pages/Monitor';
import { Transactions } from './pages/Transactions';
import { Transaction } from './pages/Transaction';
import { Accounts } from './pages/Accounts';
import { Account } from './pages/Account';
import { MyAccount } from './pages/MyAccount';
import { Login } from './pages/Login';
import { Register } from './pages/Register';
import { Profile } from './pages/Profile';
import { NotFound } from './pages/NotFound';
import { RequireAuth } from './auth/RequireAuth';
import { RequirePage } from './auth/RequirePage';
import { IAMPlaceholder } from './iam/Placeholder';
import { setUnauthorizedHandler } from './api/client';

// page is a screen behind a login and its page code (internal/iam/catalog):
// the user sees it only if GET /iam/me lists the code (IAM M4.2).
const page = (code: string, screen: ReactNode) => (
  <RequireAuth>
    <RequirePage code={code}>{screen}</RequirePage>
  </RequireAuth>
);

// Every route, with its page code. TestWebRoutesHavePages (Go) checks that
// each path here has a page entry in the catalog, and the reverse.
export function App() {
  const navigate = useNavigate();
  useEffect(() => {
    setUnauthorizedHandler(() => navigate('/login', { replace: true }));
    return () => setUnauthorizedHandler(null);
  }, [navigate]);

  return (
    <Routes>
      <Route element={<Layout />}>
        <Route index element={page('page.monitor', <Monitor />)} />
        <Route path="transactions" element={page('page.transactions', <Transactions />)} />
        <Route path="transactions/:id" element={page('page.transaction', <Transaction />)} />
        <Route path="accounts" element={page('page.accounts', <Accounts />)} />
        <Route path="accounts/:id" element={page('page.account', <Account />)} />
        <Route
          path="iam/users"
          element={page(
            'page.iam.users',
            <IAMPlaceholder title="Users" what="Find a user, see their groups and access, disable them or end their sessions." />,
          )}
        />
        <Route
          path="iam/users/:id"
          element={page('page.iam.user', <IAMPlaceholder title="User" what="One user's groups, access and actions." />)}
        />
        <Route
          path="iam/groups"
          element={page('page.iam.groups', <IAMPlaceholder title="Groups" what="Groups, their members and roles." />)}
        />
        <Route
          path="iam/groups/:id"
          element={page('page.iam.group', <IAMPlaceholder title="Group" what="One group's members and roles." />)}
        />
        <Route
          path="iam/roles"
          element={page('page.iam.roles', <IAMPlaceholder title="Roles" what="Roles and the access each one grants." />)}
        />
        <Route
          path="iam/roles/:id"
          element={page('page.iam.role', <IAMPlaceholder title="Role" what="One role's access entries and groups." />)}
        />
        <Route
          path="iam/audit"
          element={page(
            'page.iam.audit',
            <IAMPlaceholder title="Audit log" what="Every identity and access change, with who, when and why." />,
          )}
        />
        <Route
          path="iam/access"
          element={page(
            'page.iam.access',
            <IAMPlaceholder title="Access catalog" what="Every API route and console page, and its access code." />,
          )}
        />
        <Route path="login" element={<Login />} />
        <Route path="register" element={<Register />} />
        <Route path="profile" element={page('page.profile', <Profile />)} />
        <Route path="me" element={page('page.my_account', <MyAccount />)} />
        <Route path="*" element={<NotFound />} />
      </Route>
    </Routes>
  );
}
