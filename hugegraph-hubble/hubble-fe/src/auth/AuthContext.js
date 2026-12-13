/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the
 * License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

import {
    createContext,
    useCallback,
    useContext,
    useEffect,
    useMemo,
    useRef,
    useState,
} from 'react';
import {useLocation} from 'react-router-dom';
import * as api from '../api/index';
import {AUTH_REVALIDATE_EVENT} from '../utils/authEvents';
import {getUser, USER_CHANGE_EVENT} from '../utils/user';
import {isAuthEnabled} from '../utils/config';

const REFRESH_INTERVAL_MS = 60_000;
const MIN_REFRESH_INTERVAL_MS = 5_000;
const REVALIDATION_REPLACEMENT_MS = 40;
const emptyState = {loading: false, context: null, error: null};
const loadingState = {...emptyState, loading: true};
const AuthContext = createContext({
    ...emptyState,
    identityEpoch: 0,
    hasCapability: () => false,
    refresh: () => Promise.resolve(),
});

const isSignedIn = () => Boolean(getUser()?.id);
const shouldLoadContext = () => isSignedIn() || !isAuthEnabled();

const unwrapContext = response => {
    if (response?.status !== 200 || !response.data
        || !Array.isArray(response.data.capabilities)) {
        const error = new Error(`auth_context_${response?.status ?? 'invalid'}`);
        error.status = response?.status;
        throw error;
    }
    return response.data;
};

const AuthContextProvider = ({children}) => {
    const location = useLocation();
    const epochRef = useRef(0);
    const latestRequestRef = useRef(0);
    const inFlightRef = useRef(null);
    const lastSuccessRef = useRef(0);
    const [identityEpoch, setIdentityEpoch] = useState(0);
    const [state, setState] = useState(() => (
        shouldLoadContext() ? loadingState : emptyState
    ));

    const cancelInFlight = useCallback(() => {
        const request = inFlightRef.current;
        inFlightRef.current = null;
        request?.controller.abort();
    }, []);

    const load = useCallback(({force = false, revalidation = false} = {}) => {
        if (!shouldLoadContext()) {
            setState(emptyState);
            return Promise.resolve(null);
        }
        const epoch = epochRef.current;
        const now = Date.now();
        if (!force && lastSuccessRef.current > 0
            && now - lastSuccessRef.current < MIN_REFRESH_INTERVAL_MS) {
            return Promise.resolve(null);
        }
        if (!force && inFlightRef.current?.epoch === epoch) {
            return inFlightRef.current.promise;
        }

        const requestId = ++latestRequestRef.current;
        cancelInFlight();
        const controller = new AbortController();
        if (force) {
            setState(loadingState);
        }
        const promise = api.auth.context({signal: controller.signal})
            .then(response => {
                if (controller.signal.aborted) return null;
                const context = unwrapContext(response);
                if (epoch === epochRef.current
                    && requestId === latestRequestRef.current
                    && shouldLoadContext()) {
                    lastSuccessRef.current = Date.now();
                    setState({loading: false, context, error: null});
                }
                return context;
            })
            .catch(error => {
                if (controller.signal.aborted) return null;
                if (epoch === epochRef.current
                    && requestId === latestRequestRef.current) {
                    setState({loading: false, context: null, error});
                }
                throw error;
            })
            .finally(() => {
                if (inFlightRef.current?.requestId === requestId) {
                    inFlightRef.current = null;
                }
            });
        inFlightRef.current = {epoch, requestId, promise, controller, revalidation};
        return promise;
    }, [cancelInFlight]);

    useEffect(() => {
        const identityChanged = () => {
            epochRef.current += 1;
            latestRequestRef.current += 1;
            cancelInFlight();
            lastSuccessRef.current = 0;
            setIdentityEpoch(epochRef.current);
            if (shouldLoadContext()) {
                load({force: true}).catch(() => undefined);
            }
            else {
                setState(emptyState);
            }
        };
        window.addEventListener(USER_CHANGE_EVENT, identityChanged);
        return () => window.removeEventListener(
            USER_CHANGE_EVENT,
            identityChanged
        );
    }, [cancelInFlight, load]);

    useEffect(() => {
        load().catch(() => undefined);
    }, [load, location.pathname, location.search]);

    useEffect(() => {
        let pending = null;
        let replacementTimer;
        const revalidate = () => {
            if (!shouldLoadContext()) return;
            const epoch = epochRef.current;
            const sameBatch = pending?.epoch === epoch;
            if (sameBatch && pending.refreshAfter === latestRequestRef.current) return;

            // An in-flight response may have sampled permissions before this 403.
            const replacing = inFlightRef.current?.revalidation;
            const refreshAfter = ++latestRequestRef.current;
            setState(loadingState);
            cancelInFlight();
            if (sameBatch) {
                pending.refreshAfter = refreshAfter;
                return;
            }

            window.clearTimeout(replacementTimer);
            const batch = {epoch, refreshAfter};
            pending = batch;
            const start = () => {
                if (pending !== batch) return;
                pending = null;
                // Only launch when no request has started after the latest 403.
                if (epochRef.current === epoch
                    && latestRequestRef.current === batch.refreshAfter && shouldLoadContext()) {
                    load({force: true, revalidation: true}).catch(() => undefined);
                }
            };
            if (replacing) {
                // Give denials from separate network tasks one fixed replacement window.
                replacementTimer = window.setTimeout(start, REVALIDATION_REPLACEMENT_MS);
            }
            else {
                queueMicrotask(start);
            }
        };
        const onFocus = () => load().catch(() => undefined);
        const onVisibility = () => {
            if (document.visibilityState === 'visible') {
                onFocus();
            }
        };
        window.addEventListener(AUTH_REVALIDATE_EVENT, revalidate);
        window.addEventListener('focus', onFocus);
        document.addEventListener('visibilitychange', onVisibility);
        const timer = window.setInterval(onFocus, REFRESH_INTERVAL_MS);
        return () => {
            window.clearTimeout(replacementTimer);
            pending = null;
            cancelInFlight();
            window.removeEventListener(AUTH_REVALIDATE_EVENT, revalidate);
            window.removeEventListener('focus', onFocus);
            document.removeEventListener('visibilitychange', onVisibility);
            window.clearInterval(timer);
        };
    }, [cancelInFlight, load]);

    const value = useMemo(() => {
        const capabilities = state.context?.capabilities ?? [];
        return {
            ...state,
            identityEpoch,
            hasCapability: capability => capabilities.includes(capability),
            refresh: () => load({force: true}),
        };
    }, [identityEpoch, load, state]);

    return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
};

const useAuthContext = () => useContext(AuthContext);

export {AuthContextProvider, useAuthContext};
