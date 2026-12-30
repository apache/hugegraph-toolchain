/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

import {useCallback, useId, useRef, useState} from 'react';
import {
    UserOutlined,
    UsergroupAddOutlined,
    IdcardOutlined,
    VerifiedOutlined,
    UserSwitchOutlined,
    PropertySafetyOutlined,
    TransactionOutlined,
    InsuranceOutlined,
    ShoppingOutlined,
    CloudSyncOutlined,
    HomeOutlined,
    BankOutlined,
    ShopOutlined,
    ReadOutlined,
    MedicineBoxOutlined,
    CommentOutlined,
    ChromeOutlined,
    DribbbleOutlined,
    SlackOutlined,
    MailOutlined,
    LaptopOutlined,
    PhoneOutlined,
    WhatsAppOutlined,
    AlertOutlined,
    DashboardOutlined,
    SettingOutlined,
    StarOutlined,
    TrademarkOutlined,
    SoundOutlined,
    LockOutlined,
} from '@ant-design/icons';
import {Button, Dropdown, theme} from 'antd';
import classnames from 'classnames';

import {iconNames, resolveIconName} from '../../utils/iconNames';

import c from './index.module.scss';
import {useTranslation} from 'react-i18next';

const iconComponents = {
    UserOutlined,
    UsergroupAddOutlined,
    IdcardOutlined,
    VerifiedOutlined,
    UserSwitchOutlined,
    PropertySafetyOutlined,
    TransactionOutlined,
    InsuranceOutlined,
    ShoppingOutlined,
    CloudSyncOutlined,
    HomeOutlined,
    BankOutlined,
    ShopOutlined,
    ReadOutlined,
    MedicineBoxOutlined,
    CommentOutlined,
    ChromeOutlined,
    DribbbleOutlined,
    SlackOutlined,
    MailOutlined,
    LaptopOutlined,
    PhoneOutlined,
    WhatsAppOutlined,
    AlertOutlined,
    DashboardOutlined,
    SettingOutlined,
    StarOutlined,
    TrademarkOutlined,
    SoundOutlined,
    LockOutlined,
};

// Keep the popup in an enclosing dialog's focus scope, including during its opening animation.
const getPopupContainer = trigger => trigger.closest('[role="dialog"]') || trigger.ownerDocument.body;

const IconSelect = props => {
    const {
        value,
        onChange,
        disabled,
        id,
        'aria-describedby': describedBy,
        'aria-invalid': invalid,
    } = props;
    const {t} = useTranslation();
    const {token} = theme.useToken();
    const [selectedIcon, setSelectedIcon] = useState();
    const [open, setOpen] = useState(false);
    const triggerRef = useRef(null);
    const pickerId = useId();
    const icon = Object.prototype.hasOwnProperty.call(props, 'value') ? value : selectedIcon;
    const selectedName = resolveIconName(icon);
    const CurrentIcon = iconComponents[selectedName];
    const label = t('selector.select_icon');
    const hasValue = Boolean(icon && !disabled);
    const displayValue = hasValue ? icon : t('selector.placeholder');

    const focusSelectedIcon = useCallback(picker => {
        if (picker) {
            const frame = requestAnimationFrame(() => {
                picker.querySelector('[aria-pressed="true"]')?.focus();
            });
            return () => cancelAnimationFrame(frame);
        }
    }, []);

    const closePicker = () => {
        setOpen(false);
        triggerRef.current?.focus();
    };

    const onPickerKeyDown = event => {
        if (event.key === 'Escape') {
            event.stopPropagation();
            event.preventDefault();
            closePicker();
        } else if (event.key === 'Tab') {
            // Dropdown's window listener handles menus. Keep native Tab order for the buttons.
            event.stopPropagation();
            const options = event.currentTarget.querySelectorAll('button');
            const boundary = event.shiftKey ? options[0] : options[options.length - 1];
            if (event.target === boundary) {
                closePicker();
            }
        }
    };

    const renderPicker = () => (
        <div
            id={pickerId}
            ref={open ? focusSelectedIcon : null}
            role='dialog'
            aria-label={label}
            className={c.picker}
            style={{
                backgroundColor: token.colorBgElevated,
                borderRadius: token.borderRadiusLG,
                boxShadow: token.boxShadowSecondary,
            }}
            onKeyDown={onPickerKeyDown}
        >
            <div className={c.iconsWrapper}>
                {Object.keys(iconNames).map(item => {
                    const Icon = iconComponents[item];
                    return (
                        <button
                            type='button'
                            aria-label={iconNames[item].trim()}
                            aria-pressed={item === selectedName}
                            key={item}
                            className={classnames(c.icon, {[c.iconSelected]: item === selectedName})}
                            onClick={() => {
                                setSelectedIcon(item);
                                onChange?.(item);
                            }}
                        >
                            <Icon aria-hidden='true' />
                        </button>
                    );
                })}
            </div>
        </div>
    );

    return (
        <Dropdown
            trigger={['click']}
            placement='bottomLeft'
            disabled={disabled}
            open={open && !disabled}
            onOpenChange={setOpen}
            popupRender={renderPicker}
            getPopupContainer={getPopupContainer}
            destroyOnHidden
            arrow
        >
            <Button
                id={id}
                ref={triggerRef}
                htmlType='button'
                block
                disabled={disabled}
                className={c.trigger}
                aria-haspopup='dialog'
                aria-expanded={open && !disabled}
                aria-controls={open && !disabled ? pickerId : undefined}
                aria-label={`${label}: ${displayValue}`}
                aria-describedby={describedBy}
                aria-invalid={invalid}
            >
                <span className={hasValue ? c.value : c.placeholder}>
                    {displayValue}
                </span>
                {!disabled && <CurrentIcon aria-hidden='true' />}
            </Button>
        </Dropdown>
    );
};

export default IconSelect;
